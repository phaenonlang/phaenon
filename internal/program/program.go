// Package program is the program model: every class, function and constant
// the checker can see, where it came from, and how names resolve to it.
//
// Declarations enter the model from three kinds of source: the checked
// project files (parsed in Phaenon mode), vendor PHP found through
// Composer's autoload maps, and the embedded php-src stubs plus Phaenon's
// overlay. Vendor and stub declarations are loaded lazily, by name, and a
// declaration's signature (its resolved types) is built on first use.
package program

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/lexer"
	"github.com/phaenonlang/phaenon/internal/phpversion"
	"github.com/phaenonlang/phaenon/internal/token"
	"github.com/phaenonlang/phaenon/internal/types"
	"github.com/phaenonlang/phaenon/stdlib"
)

// Program holds every loaded declaration.
type Program struct {
	classes   map[string]*Class
	functions map[string]*Function
	constants map[string]*Constant
	// classAliases maps a name class_alias() gives a class to the class, as
	// PHP's autoloader would have run it (`class_alias(New::class,
	// Old::class)` keeps a moved class reachable under its old name).
	classAliases map[string]string
	files        map[string]*File
	order        []*File
	loaders      []Loader
	// missing remembers names no loader could find, so the lookup is not
	// repeated for every use.
	missing map[string]bool
	// override is set while the overlay loads: declarations replace
	// earlier ones instead of being ignored.
	override bool
	anon     int
	// anonymous holds the class each anonymous declaration was given, so
	// that it is declared once however often its body is checked;
	// anonymousUsers says the checked files' anonymous classes that use a
	// trait have been declared (TraitUsers).
	anonymous      map[*ast.ClassDecl]*Class
	anonymousUsers bool
	// patches are overlay declarations of classes the stubs already
	// declare, applied on top of them (see declareClass).
	patches map[string]*ast.ClassDecl
	// Problems are interop (P4) findings made while reading declarations:
	// unparsable docblocks, docblock types narrower than the signature…
	Problems []Problem
	// ConstType evaluates a constant's value expression; the checker
	// installs it (the program package cannot type expressions itself).
	ConstType func(c *Constant) types.Type
	stubs     bool
	target    phpversion.Version
	// extensionsPHP is the version of the php LoadExtensions reflected.
	extensionsPHP string
	// Parses, when set, keeps the trees of the files this program parses
	// for the next program of the same process (ParseCache).
	Parses *ParseCache
	// aliases are the type aliases, by qualified name (typealias.go).
	aliases aliasTable
	// expected are the absolute paths of the files the caller adds after
	// the loaders (Expect), which no loader preloads.
	expected map[string]bool
	// unparsed holds, by path, the source of the files the caller gave
	// this program that did not parse (NoteUnparsed).
	unparsed map[string][]byte
}

// NoteUnparsed records the source of a file given to the program that did
// not parse, so that its syntax error can be shown with its line: the
// source this program was given, and gone with the program.
func (p *Program) NoteUnparsed(path string, src []byte) {
	if p.unparsed == nil {
		p.unparsed = map[string][]byte{}
	}
	p.unparsed[path] = src
}

// SourceFile is the file at path as this program read it: one it holds,
// or one that did not parse, with its source alone; nil for any other.
func (p *Program) SourceFile(path string) *File {
	if f := p.files[path]; f != nil {
		return f
	}
	if src, ok := p.unparsed[path]; ok {
		return &File{Path: path, Src: src}
	}
	return nil
}

// Problem is a finding attached to a declaration site.
type Problem struct {
	File *File
	Span ast.Span
	Msg  string
}

// Loader finds the file that declares a class.
type Loader interface {
	// FindClass maps a lower-cased fully-qualified class name to a file
	// path, or returns false.
	FindClass(lower string) (string, bool)
	// Preload lists files to parse eagerly: Composer's `files` autoload
	// entries, which hold functions and constants no map can locate.
	Preload() []string
	// Read returns the contents of a path the loader returned.
	Read(path string) ([]byte, error)
}

// New creates an empty program.
func New() *Program {
	return &Program{
		classes:      map[string]*Class{},
		classAliases: map[string]string{},
		functions:    map[string]*Function{},
		constants:    map[string]*Constant{},
		files:        map[string]*File{},
		missing:      map[string]bool{},
		patches:      map[string]*ast.ClassDecl{},
	}
}

// Target is the PHP version the program compiles for: the oldest PHP the
// emitted code must run on (design/php-versions.md §2). The checker and the
// emitter ask it whether a construct or a library symbol needs lowering or a
// diagnostic; it is phpversion.Floor until SetTarget says otherwise.
func (p *Program) Target() phpversion.Version {
	if p == nil || p.target.IsZero() {
		return phpversion.Floor
	}
	return p.target
}

// SetTarget sets the version Target reports. phn resolves it from
// phaenon.json and composer.json; tests set it directly.
func (p *Program) SetTarget(v phpversion.Version) { p.target = v }

// Expect names the files the caller adds after the loaders, as AddFile
// will be given them. A file a loader preloads that is one of them, under
// this spelling of its path or another, is left to the caller: read from
// the loader too, it would declare everything in it a second time (a
// Composer `files` entry naming a file of the project, or its output).
func (p *Program) Expect(paths []string) {
	if p.expected == nil {
		p.expected = map[string]bool{}
	}
	for _, path := range paths {
		if real, ok := realPath(path); ok {
			p.expected[real] = true
		}
	}
}

// realPath is the absolute path of a file with its symbolic links
// resolved, so that one file reached under two spellings (a directory
// linked to another, macOS's /tmp and /private/tmp) is one path; the
// absolute path as written where it cannot be resolved.
func realPath(path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, true
	}
	return abs, true
}

// AddLoader appends a loader; loaders are consulted in order. The files it
// preloads are added now, but those Expect names.
func (p *Program) AddLoader(l Loader) {
	p.loaders = append(p.loaders, l)
	for _, path := range l.Preload() {
		if real, ok := realPath(path); ok && p.expected[real] {
			continue
		}
		src, err := l.Read(path)
		if err != nil {
			continue
		}
		mode := lexer.ModePHP
		if strings.HasSuffix(path, ".phn") {
			mode = lexer.ModePhaenon // a source behind an output
		}
		p.AddFile(path, src, mode, false) // parse errors in vendor files are ignored
	}
}

// LoadStubs declares the embedded php-src stubs and the Phaenon overlay.
func (p *Program) LoadStubs() error {
	if p.stubs {
		return nil
	}
	p.stubs = true
	for _, s := range stdlib.Stubs() {
		if _, err := p.AddFile("<stub>/"+s.Path, patchStub(s.Src), lexer.ModePHP, false); err != nil {
			return fmt.Errorf("%s: %w", s.Path, err)
		}
	}
	// The values behind the stubs' UNKNOWN constants (declareConstant fills
	// them in; the @var types stay).
	if _, err := p.AddFile("<stub>/constants.php", stdlib.Constants(), lexer.ModePHP, false); err != nil {
		return fmt.Errorf("constants.php: %w", err)
	}
	for _, s := range stdlib.Runtime() {
		mode := lexer.ModePHP
		if strings.HasSuffix(s.Path, ".phn") {
			mode = lexer.ModePhaenon // the stdlib is written in Phaenon
		}
		if _, err := p.AddFile("<stub>/"+s.Path, s.Src, mode, false); err != nil {
			return fmt.Errorf("%s: %w", s.Path, err)
		}
	}
	p.override = true
	defer func() { p.override = false }()
	for _, s := range stdlib.Overlay() {
		if _, err := p.AddFile("<stub>/"+s.Path, s.Src, lexer.ModePHP, false); err != nil {
			return fmt.Errorf("%s: %w", s.Path, err)
		}
	}
	return nil
}

// LoadSuggested declares the embedded Monolog and Sentry declarations
// (stdlib.Suggested) that the debug package's integrations are written
// against, after LoadStubs. Only the programs that check or compile the
// stdlib itself call it: in a project's program they would shadow the real
// libraries its vendor directory holds.
func (p *Program) LoadSuggested() error {
	if err := p.LoadStubs(); err != nil {
		return err
	}
	for _, s := range stdlib.Suggested() {
		if _, err := p.AddFile("<stub>/"+s.Path, s.Src, lexer.ModePHP, false); err != nil {
			return fmt.Errorf("%s: %w", s.Path, err)
		}
	}
	return nil
}

// reStubKeywordFn matches the stub declarations of functions whose names are
// keywords (`function clone(…)`, `exit`, `die`): valid for php-src's
// generator, not for PHP. The checker types those forms as syntax.
var reStubKeywordFn = regexp.MustCompile(`\bfunction (clone|exit|die)\(`)

func patchStub(src []byte) []byte {
	return reStubKeywordFn.ReplaceAll(src, []byte("function __phn_$1("))
}

// AddFile parses src and collects its declarations. Checked files are the
// ones the checker will analyse. A file added twice is returned as is.
func (p *Program) AddFile(path string, src []byte, mode lexer.Mode, checked bool) (*File, error) {
	if f, ok := p.files[path]; ok {
		return f, nil
	}
	tree, err := p.Parses.parse(path, src, mode)
	if err != nil {
		return nil, err
	}
	f := &File{Path: path, Src: src, AST: tree, Mode: mode, Checked: checked, program: p}
	p.files[path] = f
	p.order = append(p.order, f)
	p.collect(f)
	return f, nil
}

// Files returns the checked files in the order they were added.
func (p *Program) CheckedFiles() []*File {
	var out []*File
	for _, f := range p.order {
		if f.Checked {
			out = append(out, f)
		}
	}
	return out
}

// File returns a loaded file by path.
func (p *Program) File(path string) *File { return p.files[path] }

// IsStub reports a file of the embedded standard library: the php-src
// stubs, the overlay, the debug package's declarations.
func (f *File) IsStub() bool { return f != nil && strings.HasPrefix(f.Path, "<stub>/") }

// ClassPolyfilled reports whether a loader (Composer's maps: a polyfill
// package, the project) knows a file for a class the stubs declare, so the
// class exists on PHP versions older than the one that added it.
func (p *Program) ClassPolyfilled(name string) bool {
	lower := strings.ToLower(strings.TrimPrefix(name, "\\"))
	for _, l := range p.loaders {
		if _, ok := l.FindClass(lower); ok {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ lookup

// Class returns the class with the given fully-qualified name (any case,
// with or without a leading backslash), loading it if a loader knows it.
//
// A name class_alias() gives a class is followed to the class, through any
// number of aliases of aliases, as Canonical follows it. Aliases that name
// each other name no class, as in PHP, where the first class_alias() of the
// cycle fails for want of its original: the lookup ends with nil.
func (p *Program) Class(name string) *Class {
	_, key, ok := p.unalias(name, true)
	if !ok {
		return nil
	}
	return p.classes[key]
}

// unalias follows the class_alias() calls from a name to the name they end
// at, the name itself when no call aliases it, and returns that name as
// written and as a lookup key. With load, a name that is neither a class
// nor an alias yet is asked of the loaders first, since the file that
// declares it may alias it. ok is false when the aliases form a cycle: a
// name met a second time on the way.
func (p *Program) unalias(name string, load bool) (string, string, bool) {
	key := strings.ToLower(strings.TrimPrefix(name, "\\"))
	var followed []string
	for {
		// An alias wins over a declaration kept for IDEs
		// (`if (false) { class Old … }`).
		target, aliased := p.aliasTarget(key)
		if !aliased && load {
			if _, declared := p.classes[key]; !declared {
				p.load(key)
				target, aliased = p.aliasTarget(key)
			}
		}
		if !aliased {
			return name, key, true
		}
		if slices.Contains(followed, key) {
			return "", "", false
		}
		followed = append(followed, key)
		name, key = target, strings.ToLower(strings.TrimPrefix(target, "\\"))
	}
}

// aliasTarget is the class a class_alias() call points the name at, if one
// does and it is not the name itself.
func (p *Program) aliasTarget(lower string) (string, bool) {
	target, ok := p.classAliases[lower]
	return target, ok && !strings.EqualFold(target, lower)
}

// Function returns a function by fully-qualified name.
func (p *Program) Function(name string) *Function {
	return p.functions[strings.ToLower(strings.TrimPrefix(name, "\\"))]
}

// Constant returns a global constant by fully-qualified name. The namespace
// part is case-insensitive; the constant name is not.
func (p *Program) Constant(name string) *Constant {
	return p.constants[constKey(strings.TrimPrefix(name, "\\"))]
}

func constKey(fqn string) string {
	i := strings.LastIndex(fqn, "\\")
	if i < 0 {
		return fqn
	}
	return strings.ToLower(fqn[:i]) + "\\" + fqn[i+1:]
}

// load asks the loaders for a class.
func (p *Program) load(lower string) {
	if p.missing[lower] {
		return
	}
	for _, l := range p.loaders {
		path, ok := l.FindClass(lower)
		if !ok {
			continue
		}
		if _, loaded := p.files[path]; loaded {
			continue // the file was parsed but does not declare the class
		}
		src, err := l.Read(path)
		if err != nil {
			continue
		}
		mode := lexer.ModePHP
		if strings.HasSuffix(path, ".phn") {
			mode = lexer.ModePhaenon
		}
		if _, err := p.AddFile(path, src, mode, false); err != nil {
			continue
		}
		if _, ok := p.classes[lower]; ok {
			return
		}
		if target, ok := p.classAliases[lower]; ok && !strings.EqualFold(target, lower) {
			return // the file declared the name as an alias
		}
	}
	p.missing[lower] = true
}

// Classes returns every loaded class, sorted by name (for tests and tools).
func (p *Program) Classes() []*Class {
	out := make([]*Class, 0, len(p.classes))
	for _, c := range p.classes {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Functions returns every loaded function, sorted by name.
func (p *Program) Functions() []*Function {
	out := make([]*Function, 0, len(p.functions))
	for _, f := range p.functions {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (p *Program) problem(f *File, s ast.Span, format string, args ...any) {
	p.Problems = append(p.Problems, Problem{File: f, Span: s, Msg: fmt.Sprintf(format, args...)})
}

// ------------------------------------------------------------------ types.Hierarchy

// IsSubclassOf implements types.Hierarchy.
func (p *Program) IsSubclassOf(sub, super string) bool {
	sub, super = p.Canonical(sub), p.Canonical(super)
	if strings.EqualFold(sub, super) {
		return true
	}
	c := p.Class(sub)
	if c == nil {
		return false
	}
	if c.IsSubclassOf(super) {
		return true
	}
	return p.traitStandsFor(c, super)
}

// traitStandsFor answers IsSubclassOf where the subtype is a trait. A
// trait is no type a value has: in its body, self, static, $this and the
// type of `new self` are the trait's own type, and stand for the classes
// that use it, which PHPStan reads the body as. So a trait is a type
// every class using it is (`$registry->add(new self())` where each user
// implements the parameter's interface), which a trait no class uses is
// not. One way only: no class is a trait, so another user's object is
// not taken for self, and a trait named as a type in plain code accepts
// nothing, as in PHP. Every user, not one: a test one user alone decides
// is decided for no one, as the trait's body serves them all
// (design/checker.md §9, "A trait sees its users").
func (p *Program) traitStandsFor(sub *Class, super string) bool {
	if sub.Kind != ast.KindTrait {
		return false
	}
	users := p.traitRunners(sub, map[string]bool{})
	if len(users) == 0 {
		return false
	}
	for _, u := range users {
		if !p.IsSubclassOf(u.Name, super) {
			return false
		}
	}
	return true
}

// traitRunners are the classes that use a trait, directly or through a
// trait that uses it.
func (p *Program) traitRunners(t *Class, seen map[string]bool) []*Class {
	if seen[strings.ToLower(t.Name)] {
		return nil
	}
	seen[strings.ToLower(t.Name)] = true
	var out []*Class
	for _, u := range p.TraitUsers(t.Name) {
		if u.Kind == ast.KindTrait {
			out = append(out, p.traitRunners(u, seen)...)
			continue
		}
		out = append(out, u)
	}
	return out
}

// Canonical is the class a name stands for: the class itself, or the one
// class_alias() points the name at, through any number of aliases of
// aliases, as Class follows it. A name whose aliases form a cycle stands
// for no class and is returned as given. Unlike Class, Canonical loads
// nothing: it sees the aliases declared so far.
func (p *Program) Canonical(name string) string {
	if target, _, ok := p.unalias(name, false); ok {
		return target
	}
	return name
}

// IsAlias reports a name class_alias() gives another class.
func (p *Program) IsAlias(name string) bool {
	_, ok := p.classAliases[strings.ToLower(strings.TrimPrefix(name, "\\"))]
	return ok
}

// IsFinal implements types.Hierarchy.
func (p *Program) IsFinal(name string) bool {
	c := p.Class(name)
	if c != nil && c.Kind == ast.KindTrait {
		// static in a trait's body is the class using it or a subclass,
		// the class itself where every class using the trait is final
		// (traitStandsFor).
		users := p.traitRunners(c, map[string]bool{})
		for _, u := range users {
			if !p.IsFinal(u.Name) {
				return false
			}
		}
		return len(users) > 0
	}
	return c != nil && (c.Final || c.Kind == ast.KindEnum || c.Anonymous)
}

// IsFinalByKeyword implements types.Hierarchy.
func (p *Program) IsFinalByKeyword(name string) bool {
	c := p.Class(name)
	return c != nil && (c.Kind == ast.KindEnum || c.Anonymous || c.Decl != nil && c.Decl.Modifiers&ast.ModFinal != 0)
}

// Variances implements types.Hierarchy.
func (p *Program) Variances(name string) []types.Variance {
	c := p.Class(name)
	if c == nil {
		return nil
	}
	c.ensure()
	if len(c.TypeParams) == 0 {
		return nil
	}
	out := make([]types.Variance, len(c.TypeParams))
	for i, tp := range c.TypeParams {
		out[i] = tp.Variance
	}
	return out
}

// Exists implements types.Hierarchy.
func (p *Program) Exists(name string) bool { return p.Class(name) != nil }

// IteratorArgs implements types.Hierarchy: the Traversable<K, V> arguments
// a class inherits (`interface Stream extends \Traversable<int, Frame>`,
// `class Bag implements IteratorAggregate<string, T>`).
func (p *Program) IteratorArgs(c types.Class) (types.Type, types.Type, bool) {
	cl := p.Class(c.Name)
	if cl == nil {
		return nil, nil, false
	}
	args, ok := cl.SuperArgs("Traversable", c.Args)
	if !ok || len(args) != 2 {
		return nil, nil, false
	}
	return args[0], args[1], true
}

// IsInvokable implements types.Hierarchy.
func (p *Program) IsInvokable(name string) bool {
	c := p.Class(name)
	if c == nil {
		return false
	}
	c.Signature()
	return c.FindMethod("__invoke") != nil
}

// HasMethod implements types.Hierarchy.
func (p *Program) HasMethod(class, name string) (has, static, abstract bool) {
	c := p.Class(class)
	if c == nil {
		return false, false, false
	}
	c.Signature()
	m := c.FindMethod(name)
	if m == nil {
		return false, false, false
	}
	return true, m.Static, m.Abstract
}

// IsInterface implements types.Hierarchy.
func (p *Program) IsInterface(name string) bool {
	c := p.Class(name)
	return c != nil && c.Kind == ast.KindInterface
}

// SuperArgs implements types.Hierarchy.
func (p *Program) SuperArgs(c types.Class, super string) ([]types.Type, bool) {
	cl := p.Class(c.Name)
	if cl == nil {
		return nil, false
	}
	return cl.SuperArgs(super, c.Args)
}

// TraitUsers returns the loaded classes that use the trait, sorted by
// name: an anonymous class of a checked file among them, whether or not its
// body has been checked yet.
func (p *Program) TraitUsers(trait string) []*Class {
	p.declareAnonymousUsers()
	var out []*Class
	for _, c := range p.classes {
		c.ensureHeader()
		for _, t := range c.Traits {
			if strings.EqualFold(t, trait) {
				out = append(out, c)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// declareAnonymousUsers declares, once, every anonymous class of the
// checked files that uses a trait, so that the trait's users include it
// before the code around it is checked.
func (p *Program) declareAnonymousUsers() {
	if p.anonymousUsers {
		return
	}
	p.anonymousUsers = true
	for _, f := range p.order {
		if !f.Checked || f.AST == nil {
			continue
		}
		ast.Inspect(f.AST, func(n ast.Node) bool {
			if e, ok := n.(*ast.New); ok && e.Anon != nil {
				for _, m := range e.Anon.Members {
					if _, uses := m.(*ast.TraitUse); uses {
						p.DeclareAnonymous(f, f.ScopeAt(e.Anon.S.Start), e.Anon)
						break
					}
				}
			}
			return true
		})
	}
}

// PropertyType implements types.Hierarchy.
func (p *Program) PropertyType(class, name string) (types.Type, bool) {
	cl := p.Class(class)
	if cl == nil {
		return nil, false
	}
	cl.Signature()
	pr := cl.FindProperty(name)
	if pr == nil || pr.Static {
		return nil, false
	}
	return pr.Type, true
}

// IsCallableName implements types.Hierarchy: 'strval' names a function,
// 'Foo::bar' a static method.
func (p *Program) IsCallableName(name string) bool {
	name = strings.TrimPrefix(name, "\\")
	if cls, method, ok := strings.Cut(name, "::"); ok {
		c := p.Class(cls)
		if c == nil {
			return false
		}
		c.Signature()
		m := c.FindMethod(method)
		return m != nil && m.Static
	}
	return p.Function(name) != nil
}

// ------------------------------------------------------------------ files and scopes

// Partial is the checker's account of a partial application (PHP 8.6,
// design/php-versions.md §5), which the emitter needs to lower it for an
// 8.5 target: the parameters of the closure it creates, in PHP's order,
// each named and typed after the callee's parameter it stands for.
type Partial struct {
	Params []PartialParam
	// Refused says why the form has no exact 8.5 lowering; the checker
	// reports it (P1002) when the target is 8.5. Empty when it lowers.
	Refused string
	// Bound says, for a pipe's stage, why the closure written for 8.5
	// would not compute its bound arguments as the pipe does: one assigns,
	// passes a variable by reference, or reads the function it stands in
	// (func_get_args(), __FUNCTION__). Refused holds it too where the
	// pipe does not fold; where it folds, no closure is written, unless
	// the run's text cannot move, and the emitter then refuses it.
	Bound string
	// Pipe marks the right side of a pipe that PHP turns into a call
	// (`A |> f(B, ?, C)` is f(B, A, C)); Params then holds the one
	// parameter the left side goes to. Whether the pipe may be written as
	// that call is File.Folds.
	Pipe bool
	// Rest marks a `...` placeholder; Named a named argument before it.
	Rest, Named bool
	// Void says the callee returns void: a closure body calls it without
	// returning its result.
	Void bool
	// Direct marks an application called where it stands with arguments,
	// `(f(B, ...))(X)`, that the lowering writes as the call it makes,
	// `f(B, X)`, where its closure would pass on what it is given (a
	// default not written): the checker refuses nothing of a closure for
	// it.
	Direct bool
}

// PartialParam is one parameter of the closure a partial application
// creates.
type PartialParam struct {
	// Name is the callee's parameter name; a placeholder that binds into a
	// variadic parameter is named after it with its offset ($args0, …), as
	// PHP names it.
	Name string
	// Native is the callee parameter's declared type as PHP code, class
	// names fully qualified; "" when it declares none.
	Native string
	// Doc is its type for a docblock when the type says more than PHP can
	// declare (list<int>, a literal, a generic class) or than the callee's
	// parameter does (the type chosen for its type parameter), and every
	// type of a callable value's parameter but mixed, which PHP does not
	// check; "" otherwise.
	Doc string
	// DocArray says Doc is an array type, or holds one.
	DocArray bool
	// Sensitive marks the callee's #[\SensitiveParameter]: the closure's
	// parameter carries it too, or a stack trace through the closure would
	// show the argument PHP hides in the callee's frame.
	Sensitive bool
	// Typed marks a parameter PHPStan types by itself, and holds an inline
	// @var to: the application is the callback of array_map or of another
	// function PHPStan reads the callback's parameters for, and the
	// parameter's type is an array's (DocArray, or a variadic parameter,
	// an array in the body). PHPStan refuses a @var of an array type that
	// is not within what it read: the type chosen for the closure may be
	// wider (`array{int, int}` beside the `array{1, 2}` of a literal
	// argument), so the lowering writes none. Another type's @var may be
	// wider than what PHPStan read, and is written.
	Typed bool
	// Default is an optional parameter's default as PHP code that means
	// the same in any file; "" when required or when it cannot be written
	// so (Unwritable).
	Default    string
	Unwritable bool
	Optional   bool
	Variadic   bool
	ByRef      bool
	// Positional marks a parameter of a callable value's type that names
	// none (`Closure(string): int`): an argument reaches it by position
	// alone, and the closure names it $arg and its position ($arg1, …).
	Positional bool
	// Arg is the placeholder that creates the parameter (`?` or `name: ?`);
	// nil for the parameters `...` stands for.
	Arg *ast.Arg
}

// Test is the test PHP makes itself that a withdrawn `is`, `as` or `as?`
// compiled to until roadmap D26 (design/generics.md §11.4, tooling.md
// §5.6): `\is_int($x)`, `$x instanceof Foo`, `\is_array($x) &&
// \array_is_list($x)`, `\mb_check_encoding($b, 'UTF-8')` for a bytes
// operand tested as a string, without the checks the operand's PHP type
// already settles. The checker derives it for its P1001 message and for
// phn fmt, which writes Rewritten in the withdrawn test's place.
type Test struct {
	// Cond is the condition as PHP code with TestOperand wherever the
	// operand is written (`\is_int(␀[0])` tests a tuple's first element);
	// "" when the type has no test, which the checker reported.
	Cond string
	// Prec is how tightly Cond binds: written where an operand of a looser
	// operator is expected, it needs no parentheses.
	Prec Prec
	// Expected is the tested type in Phaenon's spelling, for the message
	// of the TypeError an `as` throws.
	Expected string
	// UTF8 marks a test that checks a bytes operand is UTF-8 text, the
	// conversion `$b as string` makes (design/strings.md §6). An `as` it
	// fails throws a ValueError where the encoding is the only way to fail
	// (EncodingOnly); on ?bytes that only null or the encoding can fail
	// (NullFirst), a TypeError for null and a ValueError otherwise; in any
	// other shape one TypeError that expects valid UTF-8.
	UTF8, EncodingOnly, NullFirst bool
	// Rewritten is the PHP that replaces the whole withdrawn expression
	// (Rewrite), "" where there is none; Why then says why, if anything
	// does beyond the type's own finding.
	Rewritten, Why string
}

// TestOperand stands for the operand in a Test's Cond.
const TestOperand = "\x00"

// As is the whole of the `as` the test lowers, nullable for `as?`: the
// operand where Cond holds, else a TypeError naming the expected type, a
// ValueError for bytes that are not UTF-8, or null. TestOperand stands for
// the operand.
func (t *Test) As(nullable bool) string {
	fail := "null"
	if !nullable {
		fail = "throw " + t.failure()
	}
	return t.Cond + " ? " + TestOperand + " : " + fail
}

// failure is what an `as` throws when its test fails. It reads the operand
// once, as get_debug_type() or as the null test of ?bytes.
func (t *Test) failure() string {
	const notText = "new \\ValueError('not valid UTF-8')"
	typeError := func(expected string) string {
		return "new \\TypeError(" + PHPString("expected "+expected+", got ") + " . \\get_debug_type(" + TestOperand + "))"
	}
	switch {
	case !t.UTF8:
		return typeError(t.Expected)
	case t.EncodingOnly:
		return notText
	case t.NullFirst:
		return "(" + TestOperand + " === null ? new \\TypeError(" + PHPString("expected "+t.Expected+", got null") + ") : " + notText + ")"
	}
	return typeError(t.Expected + " with valid UTF-8")
}

// TestOperandOf is what a test reads of its operand e: the expression
// beneath the parentheses, (bytes) casts and (string) casts around it, and
// whether a (string) is among them. The output erases (bytes) and writes
// (string) again before each copy of what is beneath; the checker refuses
// a (string) of what may be an object, whose __toString() would run once
// per copy. Only the operand's own wrapping counts: a cast inside a chain
// (`((bytes) $s)[0]`) is part of the expression the output copies.
func TestOperandOf(e ast.Expr) (inner ast.Expr, stringCast bool) {
	for {
		switch v := e.(type) {
		case *ast.Paren:
			e = v.Expr
			continue
		case *ast.Cast:
			switch v.Op {
			case token.T_BYTES_CAST:
				e = v.Expr
				continue
			case token.T_STRING_CAST:
				e, stringCast = v.Expr, true
				continue
			}
		}
		return e, stringCast
	}
}

// ReadsTwice reports an operand a test may write twice (design/generics.md
// §11.4, once P3012): beneath its own wrapping (TestOperandOf), a variable, a
// property or static property fetch, a constant-index read of one of
// these, or a chain of them — never a call, a new, an operator or an
// assignment, which the second reading would run again. The nullsafe
// operator is one: after the test, PHPStan knows the chain is not null and
// reports the second `?->`. A constant reads the same value every time, so
// it is one too (`Limits::MAX as int`).
func ReadsTwice(e ast.Expr) bool {
	inner, _ := TestOperandOf(e)
	return readsSame(inner)
}

func readsSame(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Paren:
		return readsSame(e.Expr)
	case *ast.Variable, *ast.ConstFetch, *ast.Name:
		return true
	case *ast.ClassConstFetch:
		if _, ok := e.Name.(*ast.Ident); !ok {
			return false
		}
		if _, ok := e.Class.(*ast.Name); ok {
			return true
		}
		return readsSame(e.Class)
	case *ast.PropertyFetch:
		if e.NullSafe {
			return false
		}
		switch e.Name.(type) {
		case *ast.Ident, *ast.Variable:
			return readsSame(e.Object)
		}
	case *ast.StaticPropertyFetch:
		if _, ok := e.Name.(*ast.Variable); !ok {
			return false
		}
		if _, ok := e.Class.(*ast.Name); ok {
			return true
		}
		return readsSame(e.Class)
	case *ast.Index:
		return e.Index != nil && constantIndex(e.Index) && readsSame(e.Array)
	}
	return false
}

func constantIndex(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Paren:
		return constantIndex(e.Expr)
	case *ast.IntLit, *ast.StringLit, *ast.Name:
		return true
	case *ast.Unary:
		_, lit := e.Expr.(*ast.IntLit)
		return lit && (e.Op == '-' || e.Op == '+')
	case *ast.ClassConstFetch:
		_, name := e.Class.(*ast.Name)
		_, ident := e.Name.(*ast.Ident)
		return name && ident
	}
	return false
}

// PHPString is s as a single-quoted PHP string literal.
func PHPString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// Prec orders the PHP operators a lowered test is written with, the
// loosest first.
type Prec uint8

const (
	PrecTernary    Prec = iota // cond ? a : b, the form of `as`
	PrecOr                     // ||
	PrecAnd                    // &&
	PrecEquality               // ===
	PrecInstanceof             // instanceof
	PrecAtom                   // a call, a constant
)

// File is one parsed source file and its namespace scopes.
type File struct {
	Path    string
	Src     []byte
	AST     *ast.File
	Mode    lexer.Mode
	Checked bool
	// Partials records each checked partial application by its argument
	// list (see Partial).
	Partials map[*ast.ArgList]*Partial
	// Folds marks each checked pipe PHP evaluates exactly as the call it
	// makes (`A |> f(B, ?, C)` as f(B, A, C)): the stage's callee and the
	// arguments before the placeholder compute the same before A as after
	// it, and A goes by value. The 8.5 lowering writes these pipes as the
	// calls (design/php-versions.md §5.3). A pipe the checker did not reach
	// is absent.
	Folds map[*ast.Binary]bool
	// Tests holds the PHP test of each checked withdrawn `is`, `as` and
	// `as?`, by its node (an *ast.IsExpr or *ast.AsExpr).
	Tests map[ast.Expr]*Test
	// Explicit holds the type the checker gave each checked `new`, call,
	// method call and static call written with explicit type arguments
	// (`new Box<string>(…)`), by its node. The emitter erases the
	// arguments and says the type to PHPStan in a @var where PHPStan
	// reads one (design/generics.md §3.4). A nil type is one the checker
	// does not vouch for: two passes over the expression gave it two
	// types, or a finding of severity error lies inside it, a type
	// argument it refused among them.
	Explicit map[ast.Expr]types.Type
	// Scopes maps statement ranges to the namespace scope in force there.
	Scopes  []ScopedRange
	lines   []int
	program *Program
}

// ScopedRange says which Scope applies to a byte range of the file.
type ScopedRange struct {
	Span  ast.Span
	Scope *Scope
}

// ScopeAt returns the namespace scope in force at a byte offset.
func (f *File) ScopeAt(off int) *Scope {
	for i := len(f.Scopes) - 1; i >= 0; i-- {
		r := f.Scopes[i]
		if r.Span.Start <= off && off < r.Span.End {
			return r.Scope
		}
	}
	if len(f.Scopes) > 0 {
		return f.Scopes[0].Scope
	}
	return &Scope{}
}

// Position converts a byte offset to a 1-based line and column.
func (f *File) Position(off int) (line, col int) {
	if f.lines == nil {
		f.lines = []int{0}
		for i, b := range f.Src {
			if b == '\n' {
				f.lines = append(f.lines, i+1)
			}
		}
	}
	i := sort.Search(len(f.lines), func(i int) bool { return f.lines[i] > off }) - 1
	if i < 0 {
		i = 0
	}
	return i + 1, off - f.lines[i] + 1
}

// Line returns the text of a 1-based line without its line break.
func (f *File) Line(n int) string {
	f.Position(0)
	if n < 1 || n > len(f.lines) {
		return ""
	}
	start := f.lines[n-1]
	end := len(f.Src)
	if n < len(f.lines) {
		end = f.lines[n] - 1
	}
	return strings.TrimRight(string(f.Src[start:end]), "\r\n")
}

// Scope is a namespace plus its imports.
type Scope struct {
	Namespace string            // "" for the global namespace
	classes   map[string]string // lower alias → FQN
	functions map[string]string // lower alias → FQN
	consts    map[string]string // alias → FQN (case-sensitive)
}

func newScope(ns string) *Scope {
	return &Scope{Namespace: ns, classes: map[string]string{}, functions: map[string]string{}, consts: map[string]string{}}
}

// Special class names that never resolve through the namespace.
func isSpecialClassName(lower string) bool {
	switch lower {
	case "self", "static", "parent":
		return true
	}
	return false
}

// reservedTypeNames are the native type keywords (never class names).
var reservedTypeNames = map[string]bool{
	"int": true, "float": true, "string": true, "bool": true, "array": true, "iterable": true,
	"callable": true, "object": true, "mixed": true, "void": true, "null": true, "never": true,
	"false": true, "true": true,
}

// ResolveClass resolves a class name in a name position (new, extends,
// instanceof, type) to a fully-qualified name. self/static/parent are
// returned lower-cased as they are.
func (s *Scope) ResolveClass(n *ast.Name) string {
	return s.ResolveClassParts(n.Kind, n.Parts)
}

// ResolveClassParts is ResolveClass on the parts of a name.
func (s *Scope) ResolveClassParts(kind ast.NameKind, parts []string) string {
	switch kind {
	case ast.NameFullyQualified:
		return strings.Join(parts, "\\")
	case ast.NameRelative:
		return s.prefix() + strings.Join(parts, "\\")
	}
	first := strings.ToLower(parts[0])
	if len(parts) == 1 && isSpecialClassName(first) {
		return first
	}
	if fqn, ok := s.classes[first]; ok {
		if len(parts) == 1 {
			return fqn
		}
		return fqn + "\\" + strings.Join(parts[1:], "\\")
	}
	return s.prefix() + strings.Join(parts, "\\")
}

// ResolveClassString resolves a class name written as a string (docblocks,
// `'Foo\Bar'` literals never go through here — they are already FQN).
func (s *Scope) ResolveClassString(name string) string {
	if strings.HasPrefix(name, "\\") {
		return name[1:]
	}
	if strings.HasPrefix(strings.ToLower(name), "namespace\\") {
		return s.prefix() + name[len("namespace\\"):]
	}
	parts := strings.Split(name, "\\")
	kind := ast.NameUnqualified
	if len(parts) > 1 {
		kind = ast.NameQualified
	}
	return s.ResolveClassParts(kind, parts)
}

// ResolveFunction returns the candidate names for an unqualified call:
// the namespaced name and the global fallback (equal for qualified names).
func (s *Scope) ResolveFunction(n *ast.Name) (namespaced, global string) {
	switch n.Kind {
	case ast.NameFullyQualified:
		fqn := strings.Join(n.Parts, "\\")
		return fqn, fqn
	case ast.NameRelative:
		fqn := s.prefix() + strings.Join(n.Parts, "\\")
		return fqn, fqn
	}
	if len(n.Parts) == 1 {
		if fqn, ok := s.functions[strings.ToLower(n.Parts[0])]; ok {
			return fqn, fqn
		}
		return s.prefix() + n.Parts[0], n.Parts[0]
	}
	// Qualified: the first part may be a class alias.
	if fqn, ok := s.classes[strings.ToLower(n.Parts[0])]; ok {
		full := fqn + "\\" + strings.Join(n.Parts[1:], "\\")
		return full, full
	}
	full := s.prefix() + strings.Join(n.Parts, "\\")
	return full, full
}

// ResolveConst is ResolveFunction for constants (case-sensitive last part).
func (s *Scope) ResolveConst(n *ast.Name) (namespaced, global string) {
	switch n.Kind {
	case ast.NameFullyQualified:
		fqn := strings.Join(n.Parts, "\\")
		return fqn, fqn
	case ast.NameRelative:
		fqn := s.prefix() + strings.Join(n.Parts, "\\")
		return fqn, fqn
	}
	if len(n.Parts) == 1 {
		if fqn, ok := s.consts[n.Parts[0]]; ok {
			return fqn, fqn
		}
		return s.prefix() + n.Parts[0], n.Parts[0]
	}
	if fqn, ok := s.classes[strings.ToLower(n.Parts[0])]; ok {
		full := fqn + "\\" + strings.Join(n.Parts[1:], "\\")
		return full, full
	}
	full := s.prefix() + strings.Join(n.Parts, "\\")
	return full, full
}

func (s *Scope) prefix() string {
	if s.Namespace == "" {
		return ""
	}
	return s.Namespace + "\\"
}

// Imports returns the class imports (alias → FQN) for unused-import checks.
func (s *Scope) Imports() map[string]string { return s.classes }

func (s *Scope) addUse(kind ast.UseKind, fqn string, alias string) {
	if alias == "" {
		alias = fqn[strings.LastIndex(fqn, "\\")+1:]
	}
	switch kind {
	case ast.UseClass:
		s.classes[strings.ToLower(alias)] = fqn
	case ast.UseFunction:
		s.functions[strings.ToLower(alias)] = fqn
	case ast.UseConst:
		s.consts[alias] = fqn
	}
}
