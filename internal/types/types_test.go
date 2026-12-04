package types

import (
	"strings"
	"testing"
)

// mapHierarchy is a test Hierarchy: parents maps a class to its direct
// supertypes.
type mapHierarchy struct {
	parents map[string][]string
	final   map[string]bool
	iface   map[string]bool
	vars    map[string][]Variance
	// supers gives the generic supertype a class passes arguments to, as a
	// function of its own arguments.
	supers map[string]func(args []Type) Class
}

func (h mapHierarchy) IsSubclassOf(sub, super string) bool {
	if strings.EqualFold(sub, super) {
		return true
	}
	for _, p := range h.parents[strings.ToLower(sub)] {
		if h.IsSubclassOf(p, super) {
			return true
		}
	}
	return false
}
func (h mapHierarchy) IsFinal(name string) bool          { return h.final[strings.ToLower(name)] }
func (h mapHierarchy) IsFinalByKeyword(name string) bool { return h.final[strings.ToLower(name)] }
func (h mapHierarchy) IsInvokable(string) bool           { return false }
func (h mapHierarchy) IsInterface(name string) bool      { return h.iface[strings.ToLower(name)] }
func (h mapHierarchy) Variances(name string) []Variance  { return h.vars[strings.ToLower(name)] }
func (h mapHierarchy) IsCallableName(name string) bool   { return false }
func (h mapHierarchy) HasMethod(string, string) (bool, bool, bool) {
	return false, false, false
}
func (h mapHierarchy) PropertyType(class, name string) (Type, bool) {
	return nil, false
}
func (h mapHierarchy) SuperArgs(c Class, super string) ([]Type, bool) {
	for range 16 {
		if strings.EqualFold(c.Name, super) {
			return c.Args, true
		}
		up := h.supers[strings.ToLower(c.Name)]
		if up == nil {
			return nil, false
		}
		c = up(c.Args)
	}
	return nil, false
}
func (h mapHierarchy) IteratorArgs(c Class) (Type, Type, bool) {
	args, ok := h.SuperArgs(c, "Traversable")
	if !ok || len(args) != 2 {
		return nil, nil, false
	}
	return args[0], args[1], true
}
func (h mapHierarchy) Exists(name string) bool {
	_, ok := h.parents[strings.ToLower(name)]
	return ok
}

var testH = mapHierarchy{
	parents: map[string][]string{
		"user":             {"Entity", "JsonSerializable"},
		"admin":            {"User"},
		"entity":           {},
		"jsonserializable": {},
		"foo":              {},
		"closure":          {},
		"traversable":      {},
		"iterator":         {"Traversable"},
		"arrayiterator":    {"Iterator"},
		"collection":       {},
	},
	final: map[string]bool{"admin": true, "foo": true},
	vars:  map[string][]Variance{"collection": {Covariant}},
}

func TestPrint(t *testing.T) {
	cases := []struct {
		t    Type
		want string
	}{
		{TMixed, "mixed"},
		{Nullable(TInt), "int|null"},
		{MakeUnion(TString, TInt, TNull), "int|string|null"},
		{MakeUnion(IntLit(1), IntLit(2)), "int<1, 2>"},
		{MakeUnion(IntLit(1), IntLit(3)), "1|3"},
		{Int{0, 9223372036854775807}, "int<0, max>"},
		{MakeUnion(TTrue, TFalse), "bool"},
		{MakeUnion(TBool, TTrue), "bool"},
		{MakeUnion(StringLit{"a"}, StringLit{"b"}), "'a'|'b'"},
		{MakeUnion(StringLit{"a"}, TString), "string"},
		// As PHPStan's ConstantStringType::export() writes them.
		{StringLit{`it's \ "q"`}, `'it\'s \\ "q"'`},
		{StringLit{"a\tb\n\r\v\f\a\b\x1b\x00\x1f \\ \" ' $"}, `"a\tb\n\r\v\f\a\b\033\000\037 \\ \" ' $"`},
		{StringLit{"é😀"}, `'é😀'`},
		{Array{Key: TArrayKey, Value: TMixed}, "array"},
		{Array{Key: TString, Value: TInt}, "array<string, int>"},
		{Array{Key: TInt, Value: TInt, List: true}, "list<int>"},
		{Array{Key: TInt, Value: TMixed, List: true, NonEmpty: true}, "non-empty-list"},
		{Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}, {Key: "b", Type: TString, Optional: true}}}, "array{a: int, b?: string}"},
		{Class{Name: "Foo\\Bar", Args: []Type{TInt}}, "Foo\\Bar<int>"},
		{ClassString{Of: NewClass("Foo")}, "class-string<Foo>"},
		{Callable{HasSig: true, Params: []CallableParam{{Type: TInt}, {Type: TString, Optional: true}}, Return: TBool}, "callable(int, string=): bool"},
		{Callable{Closure: true}, "Closure"},
		{MakeUnion(Intersection{[]Type{NewClass("A"), NewClass("B")}}, TNull), "(A&B)|null"},
		{MakeIntersection(TString, String{NonEmpty: true}), "non-empty-string"},
		{MakeIntersection(TInt, TString), "never"},
		{MakeIntersection(MakeUnion(TInt, TString), TString), "string"},
		{EnumCase{"Suit", "Hearts"}, "Suit::Hearts"},
		{MakeUnion(NewClass("Foo"), EnumCase{"Foo", "A"}), "Foo"},
		{MakeUnion(TMixed, TInt), "mixed"},
		{Iterable{TMixed, TString}, "iterable<string>"},
		{FloatLit{1}, "1.0"},
	}
	for _, c := range cases {
		if got := Print(c.t); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestSubtype(t *testing.T) {
	yes := [][2]Type{
		{IntLit(3), TInt},
		{TInt, TArrayKey},
		{TNever, TInt},
		{TInt, TMixed},
		{TTrue, TBool},
		{TBool, MakeUnion(TTrue, TFalse)},
		{MakeUnion(IntLit(1), IntLit(5)), TInt},
		{Int{0, 10}, MakeUnion(Int{0, 5}, Int{6, 10})},
		{StringLit{"a"}, String{NonEmpty: true}},
		{StringLit{"User"}, ClassString{}},
		{StringLit{"Admin"}, ClassString{Of: NewClass("User")}},
		{ClassString{Of: NewClass("Admin")}, ClassString{Of: NewClass("User")}},
		{ClassString{}, TString},
		{NewClass("Admin"), NewClass("User")},
		{NewClass("Admin"), NewClass("Entity")},
		{NewClass("User"), NewClass("JsonSerializable")},
		{NewClass("User"), TObject},
		{Array{Key: TInt, Value: TInt, List: true}, Array{Key: TArrayKey, Value: TMixed}},
		{Array{Key: TInt, Value: NewClass("Admin"), List: true}, Array{Key: TInt, Value: NewClass("User"), List: true}},
		{Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}}}, Array{Key: TString, Value: TInt}},
		{Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}, {Key: "b", Type: TInt}}}, Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}}, Unsealed: true}},
		{Shape{Entries: []ShapeEntry{{IsInt: true, IntKey: 0, Type: TInt}}}, Array{Key: TInt, Value: TInt, List: true}},
		{Array{Key: TInt, Value: TString}, Iterable{TMixed, TString}},
		{NewClass("ArrayIterator"), TIterable},
		{Callable{Closure: true}, TCallable},
		{Callable{Closure: true}, NewClass("Closure")},
		{Callable{HasSig: true, Params: []CallableParam{{Type: NewClass("User")}}, Return: TInt}, Callable{HasSig: true, Params: []CallableParam{{Type: NewClass("Admin")}}, Return: TArrayKey}},
		{Class{Name: "Collection", Args: []Type{NewClass("Admin")}}, Class{Name: "Collection", Args: []Type{NewClass("User")}}},
		{EnumCase{"Suit", "Hearts"}, NewClass("Suit")},
		{Static{&Class{Name: "User"}}, NewClass("Entity")},
		{Nullable(NewClass("User")), MakeUnion(NewClass("Entity"), TNull)},
	}
	no := [][2]Type{
		{TInt, IntLit(3)},
		{TInt, TFloat},
		{TMixed, TInt},
		{TBool, TTrue},
		{StringLit{""}, String{NonEmpty: true}},
		{StringLit{"Nope"}, ClassString{}},
		{StringLit{"User"}, ClassString{Of: NewClass("Admin")}},
		{TString, ClassString{}},
		{NewClass("User"), NewClass("Admin")},
		{NewClass("Entity"), NewClass("JsonSerializable")},
		{TObject, NewClass("User")},
		{Array{Key: TArrayKey, Value: TMixed}, Array{Key: TInt, Value: TInt, List: true}},
		{Array{Key: TInt, Value: NewClass("User"), List: true}, Array{Key: TInt, Value: NewClass("Admin"), List: true}},
		{Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}}}, Shape{Entries: []ShapeEntry{{Key: "a", Type: TInt}, {Key: "b", Type: TInt}}}},
		{NewClass("User"), TIterable},
		{TCallable, Callable{Closure: true}},
		{Callable{HasSig: true, Params: []CallableParam{{Type: NewClass("Admin")}}, Return: TInt}, Callable{HasSig: true, Params: []CallableParam{{Type: NewClass("User")}}, Return: TInt}},
		{Class{Name: "Collection", Args: []Type{NewClass("User")}}, Class{Name: "Collection", Args: []Type{NewClass("Admin")}}},
		{Nullable(NewClass("User")), NewClass("User")},
		{TVoid, TMixed},
	}
	for _, c := range yes {
		if !IsSubtype(c[0], c[1], testH) {
			t.Errorf("%s should be a subtype of %s", Print(c[0]), Print(c[1]))
		}
	}
	for _, c := range no {
		if IsSubtype(c[0], c[1], testH) {
			t.Errorf("%s should not be a subtype of %s", Print(c[0]), Print(c[1]))
		}
	}
	if !IsAcceptable(TInt, TFloat, testH) || !IsAcceptable(Nullable(TInt), Nullable(TFloat), testH) {
		t.Error("int should be acceptable for float")
	}
	if IsAcceptable(TFloat, TInt, testH) || IsAcceptable(TString, TFloat, testH) {
		t.Error("float/string should not be acceptable for int/float")
	}
}

func TestNarrow(t *testing.T) {
	cases := []struct {
		got  Type
		want string
	}{
		{Truthy(Nullable(TString)), "non-empty-string"},
		{Truthy(MakeUnion(TInt, TFalse, TNull)), "int<min, -1>|int<1, max>"},
		{Falsy(Nullable(TString)), "''|'0'|null"},
		{Falsy(TInt), "0"},
		{Falsy(Array{Key: TArrayKey, Value: TMixed}), "array{}"},
		{Intersect(Nullable(NewClass("User")), NewClass("Admin"), testH), "Admin"},
		{Intersect(NewClass("Entity"), NewClass("User"), testH), "User"},
		{Intersect(NewClass("Entity"), NewClass("JsonSerializable"), testH), "Entity&JsonSerializable"},
		{Intersect(TMixed, TInt, testH), "int"},
		{Intersect(MakeUnion(TInt, TString, TNull), TScalar, testH), "int|string"},
		{Subtract(Nullable(NewClass("User")), TNull, testH), "User"},
		{Subtract(MakeUnion(NewClass("User"), NewClass("Foo")), NewClass("Entity"), testH), "Foo"},
		{Subtract(TBool, TTrue, testH), "false"},
		{Subtract(Int{0, 3}, IntLit(0), testH), "int<1, 3>"},
		{Subtract(TMixed, TNull, testH), "mixed"},
		{Substitute(Array{Key: TInt, Value: Param{Name: "T"}, List: true}, map[string]Type{"T": NewClass("User")}), "list<User>"},
	}
	for _, c := range cases {
		if got := Print(c.got); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	k, v, ok := IterableKV(MakeUnion(Array{Key: TString, Value: TInt}, Class{Name: "ArrayIterator", Args: []Type{TInt, NewClass("User")}}), testH)
	if !ok || Print(k) != "int|string" || Print(v) != "int|User" {
		t.Errorf("IterableKV: %v %s %s", ok, Print(k), Print(v))
	}
	if _, _, ok := IterableKV(TInt, testH); ok {
		t.Error("int is not iterable")
	}
	if Overlaps(NewClass("Foo"), NewClass("User"), testH) {
		t.Error("final Foo and User do not overlap")
	}
	if !Overlaps(NewClass("Entity"), NewClass("JsonSerializable"), testH) {
		t.Error("two non-final classes may overlap")
	}
	if Overlaps(StringLit{"a"}, StringLit{"b"}, testH) || Overlaps(TInt, TString, testH) {
		t.Error("disjoint literals/kinds must not overlap")
	}
}

func TestNative(t *testing.T) {
	cases := []struct {
		t    Type
		want string
	}{
		{Nullable(NewClass("Foo")), "?\\Foo"},
		{Array{Key: TInt, Value: TInt, List: true}, "array"},
		{MakeUnion(TInt, TString, TNull), "int|string|null"},
		{Param{Name: "T", Bound: NewClass("Foo")}, "\\Foo"},
		{Param{Name: "T"}, "mixed"},
		{Callable{Closure: true, HasSig: true, Return: TInt}, "\\Closure"},
		{Nullable(Callable{Closure: true, HasSig: true, Return: TInt}), "?\\Closure"},
		{Callable{HasSig: true, Return: TInt}, "callable"},
		{MakeUnion(IntLit(1), IntLit(2)), "int"},
		{Static{&Class{Name: "A"}}, "static"},
	}
	for _, c := range cases {
		got, ok := Native(c.t)
		if !ok || got != c.want {
			t.Errorf("Native(%s) = %q, %v; want %q", Print(c.t), got, ok, c.want)
		}
	}
}

// TestTraversal: Walk, MapDeep and Substitute reach a type wherever a type
// can hold one, an object shape's properties and a conditional's subject
// and target included.
func TestTraversal(t *testing.T) {
	param := Param{Name: "T"}
	holders := []struct {
		name string
		t    Type
	}{
		{"union", Union{Types: []Type{param, TNull}}},
		{"intersection", Intersection{[]Type{NewClass("Entity"), param}}},
		{"array key", Array{Key: param, Value: TInt}},
		{"array value", Array{Key: TInt, Value: param}},
		{"shape", Shape{Entries: []ShapeEntry{{Key: "value", Type: param}}}},
		{"object shape", ObjectShape{Entries: []ShapeEntry{{Key: "value", Type: param}}}},
		{"object shape in an intersection", Intersection{[]Type{NewClass("Entity"), ObjectShape{Entries: []ShapeEntry{{Key: "value", Type: param}}}}}},
		{"type argument", Class{Name: "Collection", Args: []Type{param}}},
		{"class-string", ClassString{Of: param}},
		{"iterable", Iterable{Key: TInt, Value: param}},
		{"callable parameter", Callable{HasSig: true, Params: []CallableParam{{Type: param}}, Return: TVoid}},
		{"callable return", Callable{HasSig: true, Return: param}},
		{"conditional subject", Conditional{Subject: param, Target: TInt, Then: TString, Else: TNull}},
		{"conditional target", Conditional{ParamName: "x", Target: Class{Name: "Collection", Args: []Type{param}}, Then: TString, Else: TNull}},
		{"conditional branch", Conditional{ParamName: "x", Target: TInt, Then: param, Else: TNull}},
	}
	toInt := func(m Type) Type {
		if _, ok := m.(Param); ok {
			return TInt
		}
		return m
	}
	for _, h := range holders {
		if !ContainsParam(h.t, "T") {
			t.Errorf("%s: Walk does not reach T in %s", h.name, Print(h.t))
		}
		if got := MapDeep(h.t, toInt); ContainsParam(got, "T") {
			t.Errorf("%s: MapDeep leaves T in %s", h.name, Print(got))
		}
		if got := Substitute(h.t, map[string]Type{"T": TInt}); ContainsParam(got, "T") {
			t.Errorf("%s: Substitute leaves T in %s", h.name, Print(got))
		}
	}
	// A conditional on a parameter's argument (`$x is T ? … : …`) has no
	// subject of its own, and gets none.
	c, ok := MapDeep(Conditional{ParamName: "x", Target: param, Then: TString, Else: TNull}, toInt).(Conditional)
	if !ok || c.Subject != nil || c.ParamName != "x" || !Equal(c.Target, TInt) {
		t.Errorf("MapDeep of a conditional on a parameter: %#v", c)
	}
}

// TestCallableShape: the array form of a callable is another type than the
// shape that lists the same entries, and stays callable when a type
// parameter in it is substituted.
func TestCallableShape(t *testing.T) {
	entries := []ShapeEntry{{IsInt: true, IntKey: 0, Type: Param{Name: "T"}}, {IsInt: true, IntKey: 1, Type: TString}}
	callable := Shape{List: true, Callable: true, Entries: entries}
	plain := Shape{List: true, Entries: entries}
	if Equal(callable, plain) || Equal(plain, callable) {
		t.Error("a callable array equals the shape that is not known to be callable")
	}
	if !Equal(callable, Shape{List: true, Callable: true, Entries: entries}) {
		t.Error("a callable array does not equal itself")
	}
	if got, ok := Substitute(callable, map[string]Type{"T": TObject}).(Shape); !ok || !got.Callable || !got.List {
		t.Errorf("Substitute: %#v, want the callable list shape", got)
	}
	if got, ok := Substitute(plain, map[string]Type{"T": TObject}).(Shape); !ok || got.Callable {
		t.Errorf("Substitute: %#v, want a shape that is not callable", got)
	}
}

// TestCallableMeet: a string, an array and an iterable met with callable
// are its string and array forms, as PHPStan meets them; what may be no
// callable stays in the false branch of the test.
func TestCallableMeet(t *testing.T) {
	pair := func(a, b Type) Shape {
		return Shape{List: true, Entries: []ShapeEntry{{IsInt: true, IntKey: 0, Type: a}, {IsInt: true, IntKey: 1, Type: b}}}
	}
	cases := []struct {
		got  Type
		want string
	}{
		{Intersect(TString, TCallable, testH), "callable-string"},
		{Intersect(String{Lowercase: true}, TCallable, testH), "callable-string"},
		{Intersect(String{Numeric: true}, TCallable, testH), "never"},
		{Intersect(TString, TClosure, testH), "never"},
		{Intersect(ClassString{}, TCallable, testH), "callable&class-string"},
		{Intersect(ClassString{Of: NewClass("Foo")}, TCallable, testH), "callable&class-string<Foo>"},
		{Subtract(ClassString{}, TCallable, testH), "class-string"},
		{Subtract(ClassString{Callable: true}, TCallable, testH), "never"},
		{MakeUnion(ClassString{Callable: true}, TCallable), "callable"},
		{MakeUnion(ClassString{}, ClassString{Callable: true}), "class-string"},
		{MakeUnion(ClassString{Callable: true}, TInt), "int|(callable&class-string)"},
		{Intersect(MakeUnion(TInt, TString), TCallable, testH), "callable-string"},
		{Intersect(TArray, TCallable, testH), "list{string|object, string}"},
		{Intersect(Array{Key: TInt, Value: TString, List: true}, TCallable, testH), "list{string, string}"},
		{Intersect(Array{Key: TInt, Value: TInt, List: true}, TCallable, testH), "never"},
		{Intersect(Array{Key: TArrayKey, Value: TObject}, TCallable, testH), "never"},
		{Intersect(pair(TInt, TInt), TCallable, testH), "list{int, int}"},
		{Intersect(Shape{Entries: []ShapeEntry{{Key: "a", Type: TString}, {Key: "b", Type: TString}}}, TCallable, testH), "never"},
		{Intersect(TIterable, TCallable, testH), "list{string|object, string}|(Traversable&callable)"},
		{Subtract(TString, TCallable, testH), "string"},
		{Subtract(String{Callable: true, NonEmpty: true}, TCallable, testH), "never"},
		{Subtract(pair(TObject, StringLit{"m"}), TCallable, testH), "list{object, 'm'}"},
		{Subtract(CallableArray, TCallable, testH), "never"},
	}
	for _, c := range cases {
		if got := Print(c.got); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	if s, ok := Intersect(pair(TInt, TInt), TCallable, testH).(Shape); !ok || !s.Callable {
		t.Error("a two-entry list met with callable is not known to be callable")
	}
	if !IsSubtype(String{Callable: true}, Callable{HasSig: true, Return: TString}, testH) {
		t.Error("a callable-string is not taken for a callable of any signature")
	}
	if IsSubtype(String{Callable: true}, TClosure, testH) || IsSubtype(CallableArray, TClosure, testH) {
		t.Error("a callable's string or array form is taken for a Closure")
	}
	found := ClassString{Callable: true}
	if !IsSubtype(found, Callable{HasSig: true, Return: TString}, testH) || !IsSubtype(found, String{Callable: true}, testH) ||
		!IsSubtype(found, ClassString{}, testH) || IsSubtype(found, TClosure, testH) {
		t.Error("a class-string is_callable() found callable is not taken for a callable or a callable-string, " +
			"or not for a class-string, or is taken for a Closure")
	}
	if IsSubtype(ClassString{}, TCallable, testH) || IsSubtype(ClassString{}, String{Callable: true}, testH) ||
		IsSubtype(ClassString{}, found, testH) {
		t.Error("a class-string no test proved callable is taken for a callable or a callable-string")
	}
	declared, proved := String{Callable: true}, String{Callable: true, NonEmpty: true}
	if IsSubtype(declared, String{NonEmpty: true}, testH) || !IsSubtype(proved, String{NonEmpty: true}, testH) {
		t.Error("a declared callable-string is taken for a non-empty-string, or a proved one is not")
	}
	if !Overlaps(declared, StringLit{""}, testH) || Overlaps(proved, StringLit{""}, testH) || Overlaps(proved, StringLit{"123"}, testH) {
		t.Error("a declared callable-string proves, or a proved one does not")
	}
	if got := Print(Intersect(proved, String{Numeric: true}, testH)); got != "never" {
		t.Errorf("a proved callable-string met with a numeric-string is %s", got)
	}
	if Overlaps(TClosure, TIterable, testH) || Overlaps(TClosure, TString, testH) {
		t.Error("a Closure overlaps an iterable or a string")
	}
}

// TestBenevolent: PHPStan's benevolent union is accepted where one of its
// members is, held as an ordinary union where a type is held, and kept by
// a union only where every member is one of its.
func TestBenevolent(t *testing.T) {
	h := mapHierarchy{}
	plain := MakeUnion(TInt, TFloat)
	b := Benevolent(plain)
	if Equal(b, plain) || !IsBenevolent(b) || IsBenevolent(plain) {
		t.Fatal("a benevolent int|float equals the ordinary one")
	}
	for _, c := range []struct {
		name  string
		t     Type
		kept  bool
		print string
	}{
		{"alone", MakeUnion(b), true, "int|float"},
		{"with 0", MakeUnion(b, IntLit(0)), true, "int|float"},
		{"with 1.5", MakeUnion(FloatLit{V: 1.5}, b), true, "int|float"},
		{"with an ordinary int|float", MakeUnion(plain, b), true, "int|float"},
		{"with null", MakeUnion(b, TNull), false, "int|float|null"},
		{"with a string", MakeUnion(b, TString), false, "int|float|string"},
		{"mapped", Map(b, func(m Type) Type { return m }), false, "int|float"},
	} {
		if IsBenevolent(c.t) != c.kept || Print(c.t) != c.print {
			t.Errorf("%s: %s, benevolent %v; want %s, benevolent %v", c.name, Print(c.t), IsBenevolent(c.t), c.print, c.kept)
		}
	}
	for _, want := range []Type{TInt, TFloat} {
		if !IsAcceptable(b, want, h) || IsSubtype(b, want, h) {
			t.Errorf("for %s: want accepted and held as an ordinary union", Print(want))
		}
		if IsAcceptable(plain, want, h) && want == TInt {
			t.Errorf("an ordinary int|float is accepted for an int")
		}
		list := Array{Key: TInt, Value: want, List: true}
		if !IsAcceptable(Shape{List: true, Entries: []ShapeEntry{{IsInt: true, Type: b}}}, list, h) ||
			!IsAcceptable(Array{Key: TInt, Value: b, List: true, NonEmpty: true}, list, h) {
			t.Errorf("in a list, for list<%s>: want accepted", Print(want))
		}
	}
	if IsAcceptable(b, TString, h) || IsAcceptable(Shape{List: true, Entries: []ShapeEntry{{IsInt: true, Type: b}}}, Array{Key: TInt, Value: TString, List: true}, h) {
		t.Error("accepted for a string")
	}
	two := Shape{Entries: []ShapeEntry{{Key: "ratio", Type: b}, {Key: "count", Type: b}}}
	if !IsAcceptable(two, Shape{Entries: []ShapeEntry{{Key: "ratio", Type: TFloat}, {Key: "count", Type: TInt}}}, h) {
		t.Error("two entries are not decided each on its own")
	}
	if got := Substitute(b, map[string]Type{"T": TInt}); !IsBenevolent(got) {
		t.Errorf("Substitute: %s, want it benevolent", Print(got))
	}
}

// TestFalsyObjects: no object is falsy, one known by its properties included.
func TestFalsyObjects(t *testing.T) {
	shape := ObjectShape{Entries: []ShapeEntry{{Key: "a", Type: TInt}}}
	cases := []struct {
		got  Type
		want string
	}{
		{Falsy(shape), "never"},
		{Falsy(Nullable(shape)), "null"},
		{Falsy(MakeUnion(shape, TInt)), "0"},
		{Falsy(Intersection{[]Type{NewClass("Entity"), shape}}), "never"},
		{Truthy(Nullable(shape)), "object{a: int}"},
	}
	for _, c := range cases {
		if got := Print(c.got); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// TestTextBytes: string&bytes, what `is string` makes of bytes
// (design/strings.md §6), is a value of both types, absorbed by either in
// a union, disjoint from what neither is, and a string to PHP.
func TestTextBytes(t *testing.T) {
	tb := TTextBytes
	if got := Print(tb); got != "string&bytes" {
		t.Errorf("Print = %q", got)
	}
	if !Equal(MakeIntersection(TBytes, TString), tb) || !Equal(MakeIntersection(TString, TBytes), tb) {
		t.Errorf("MakeIntersection(string, bytes) = %s", Print(MakeIntersection(TString, TBytes)))
	}
	for _, super := range []Type{TString, TBytes, MakeUnion(TString, TNull), MakeUnion(TString, TBytes), TMixed} {
		if !IsSubtype(tb, super, nil) {
			t.Errorf("string&bytes is not a subtype of %s", Print(super))
		}
	}
	for _, sub := range []Type{TString, TBytes, StringLit{V: ""}} {
		if IsSubtype(sub, tb, nil) {
			t.Errorf("%s is a subtype of string&bytes", Print(sub))
		}
	}
	for _, c := range []struct {
		u    Type
		want string
	}{
		{MakeUnion(tb, TBytes), "bytes"},
		{MakeUnion(TBytes, tb), "bytes"},
		{MakeUnion(tb, TString), "string"},
		{MakeUnion(tb, TNull), "(string&bytes)|null"},
	} {
		if got := Print(c.u); got != c.want {
			t.Errorf("union = %q, want %q", got, c.want)
		}
	}
	for _, y := range []Type{TString, TBytes, StringLit{V: ""}, TMixed} {
		if !Overlaps(tb, y, nil) || !Overlaps(y, tb, nil) {
			t.Errorf("string&bytes does not overlap %s", Print(y))
		}
	}
	for _, y := range []Type{TInt, TNull, NewClass("Foo"), TArray} {
		if Overlaps(tb, y, nil) || Overlaps(y, tb, nil) {
			t.Errorf("string&bytes overlaps %s", Print(y))
		}
	}
	if got := Intersect(tb, TString, nil); !Equal(got, tb) {
		t.Errorf("Intersect(string&bytes, string) = %s", Print(got))
	}
	if got := Intersect(tb, TInt, nil); !Equal(got, TNever) {
		t.Errorf("Intersect(string&bytes, int) = %s", Print(got))
	}
	if got := Intersect(TBytes, TString, nil); !Equal(got, TNever) {
		t.Errorf("Intersect(bytes, string) = %s: is_string() checks no UTF-8", Print(got))
	}
	// Met with more text, it stays one intersection of text and bytes.
	lit := StringLit{V: "x"}
	for _, c := range []struct {
		got  Type
		want string
	}{
		{MakeIntersection(tb, lit), "'x'&bytes"},
		{MakeIntersection(lit, tb), "'x'&bytes"},
		{Intersect(tb, lit, nil), "'x'&bytes"},
		{MakeIntersection(tb, String{NonEmpty: true}), "non-empty-string&bytes"},
		{MakeIntersection(tb, TBytes), "string&bytes"},
		{MakeIntersection(tb, tb), "string&bytes"},
		{MakeIntersection(tb, TInt), "never"},
	} {
		if Print(c.got) != c.want {
			t.Errorf("meet = %s, want %s", Print(c.got), c.want)
		}
		if c.want != "never" && !IsTextBytes(c.got) {
			t.Errorf("%s is not text and bytes", c.want)
		}
	}
	if got := TextSide(MakeIntersection(tb, lit)); !Equal(got, lit) {
		t.Errorf("TextSide = %s", Print(got))
	}
	if got := Erase(tb); !Equal(got, TString) {
		t.Errorf("Erase = %s", Print(got))
	}
	if got, ok := Native(tb); !ok || got != "string" {
		t.Errorf("Native = %q, %v", got, ok)
	}
}

// PrintQualified is the text of an emitted docblock, read in a file of any
// namespace: a class name carries its backslash, Closure among them, and a
// callable's signature is bracketed where a union would otherwise read as
// its return type.
func TestPrintQualifiedClosure(t *testing.T) {
	closure := Callable{Closure: true, HasSig: true, Params: []CallableParam{{Type: TInt}}, Return: TInt}
	cases := []struct {
		t          Type
		want, bare string
	}{
		{closure, `\Closure(int): int`, `Closure(int): int`},
		{TClosure, `\Closure`, `Closure`},
		{Nullable(closure), `(\Closure(int): int)|null`, `(Closure(int): int)|null`},
		{Callable{Closure: true, HasSig: true, Return: MakeUnion(TInt, TString)}, `\Closure(): (int|string)`, `Closure(): int|string`},
		{Shape{Entries: []ShapeEntry{{Key: "run", Type: closure}, {Key: "who", Type: NewClass(`App\User`)}}}, `array{run: \Closure(int): int, who: \App\User}`, `array{run: Closure(int): int, who: App\User}`},
		{Array{Key: TInt, Value: closure, List: true}, `list<\Closure(int): int>`, `list<Closure(int): int>`},
		{Callable{HasSig: true, Return: TInt}, `callable(): int`, `callable(): int`},
		{Callable{Closure: true, Pure: true, HasSig: true, Return: TInt}, `pure-Closure(): int`, `pure-Closure(): int`},
		// A shape that names no key and admits any is any array.
		{Shape{Unsealed: true}, `array<mixed>`, `array{...}`},
		{Shape{Unsealed: true, Entries: []ShapeEntry{{Key: "id", Type: TInt}}}, `array{id: int, ...}`, `array{id: int, ...}`},
		{Shape{}, `array{}`, `array{}`},
		// bytes is a string to PHPStan, which would read the word as a class.
		{TBytes, `string`, `bytes`},
		{MakeUnion(TString, TBytes), `string`, `string|bytes`},
		{Nullable(TBytes), `string|null`, `null|bytes`},
		{TTextBytes, `string`, `string&bytes`},
		{Shape{Entries: []ShapeEntry{{Key: "body", Type: TBytes}, {Key: "f", Type: Callable{Closure: true, HasSig: true, Params: []CallableParam{{Type: TBytes}}, Return: TBytes}}}}, `array{body: string, f: \Closure(string): string}`, `array{body: bytes, f: Closure(bytes): bytes}`},
	}
	for _, c := range cases {
		if got := PrintQualified(c.t); got != c.want {
			t.Errorf("PrintQualified: %s, want %s", got, c.want)
		}
		if got := Print(c.t); got != c.bare {
			t.Errorf("Print: %s, want %s", got, c.bare)
		}
	}
}

// An alias's expansion is printed for where the alias stood: after `?`,
// and among the members of a union or of an intersection.
func TestPrintQualifiedInPlace(t *testing.T) {
	a, b := NewClass(`App\A`), NewClass(`App\B`)
	both := Intersection{[]Type{a, b}}
	closure := Callable{Closure: true, HasSig: true, Params: []CallableParam{{Type: TInt}}, Return: TInt}
	row := Shape{Entries: []ShapeEntry{{Key: "id", Type: TInt}}}
	cases := []struct {
		t                              Type
		nullable, inUnion, inIntersect string
	}{
		{MakeUnion(TInt, TString), `int|string|null`, `int|string`, `(int|string)`},
		{Nullable(TInt), `int|null`, `int|null`, `(int|null)`},
		{both, `(\App\A&\App\B)|null`, `(\App\A&\App\B)`, `\App\A&\App\B`},
		{Nullable(both), `(\App\A&\App\B)|null`, `(\App\A&\App\B)|null`, `((\App\A&\App\B)|null)`},
		{closure, `(\Closure(int): int)|null`, `(\Closure(int): int)`, `(\Closure(int): int)`},
		{TClosure, `?\Closure`, `\Closure`, `\Closure`},
		{row, `?array{id: int}`, `array{id: int}`, `array{id: int}`},
		{a, `?\App\A`, `\App\A`, `\App\A`},
		{TBytes, `?string`, `string`, `string`},
	}
	for _, c := range cases {
		if got := PrintQualifiedNullable(c.t); got != c.nullable {
			t.Errorf("?%s: %s, want %s", Print(c.t), got, c.nullable)
		}
		if got := PrintQualifiedMember(c.t, false); got != c.inUnion {
			t.Errorf("%s in a union: %s, want %s", Print(c.t), got, c.inUnion)
		}
		if got := PrintQualifiedMember(c.t, true); got != c.inIntersect {
			t.Errorf("%s in an intersection: %s, want %s", Print(c.t), got, c.inIntersect)
		}
	}
	// The native spelling brackets an intersection in a union, PHP's DNF.
	for _, c := range []struct {
		t    Type
		want string
	}{
		{Nullable(both), `(\App\A&\App\B)|null`},
		{MakeUnion(TInt, both), `int|(\App\A&\App\B)`},
		{both, `\App\A&\App\B`},
		{Nullable(a), `?\App\A`},
	} {
		if got, ok := Native(c.t); !ok || got != c.want {
			t.Errorf("Native(%s) = %q, want %q", Print(c.t), got, c.want)
		}
	}
}

// TestDescribeCutsLiterals: a literal in a message is cut at 20
// characters as Nette's Strings::truncate cuts it for PHPStan (the values
// are its), but one shaped as a namespaced class's name; Print keeps it
// whole.
func TestDescribeCutsLiterals(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"short", "short"},
		{"exactly twenty chars", "exactly twenty chars"},
		{"twenty-one characters", "twenty-one…"},
		{"abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrs…"},
		{"one two three four five six", "one two three four…"},
		{"héllo wörld ünïcode ñ and more", "héllo wörld ünïcode…"},
		{"a/b/c/d/e/f/g/h/i/j/k/l/m", "a/b/c/d/e/f/g/h/i/j…"},
	} {
		if got := Describe(StringLit{c.in}); got != quoteString(c.want) {
			t.Errorf("%q: %s, want %s", c.in, got, quoteString(c.want))
		}
	}
	long := `App\Domain\Ordering\OrderPlacedEvent`
	if got := Describe(StringLit{long}); got != quoteString(long) {
		t.Errorf("class name cut: %s", got)
	}
	if got := Print(StringLit{"abcdefghijklmnopqrstuvwxyz"}); got != "'abcdefghijklmnopqrstuvwxyz'" {
		t.Errorf("Print cut a literal: %s", got)
	}
}
