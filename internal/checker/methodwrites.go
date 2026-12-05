package checker

import (
	"slices"
	"strings"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/program"
	"github.com/phaenonlang/phaenon/internal/types"
)

// A method of the class that writes a property takes away what the flow
// had decided of it.
//
// PHPStan takes a call of a method that returns a value to write nothing
// of its object (a void or impure one forgets it all: forgetOwnScope). A
// method that does write a property would then leave a test of it decided
// by what was assigned or tested before the call: in `$this->line = -1;
// while ($this->next()) { if (0 === $this->line) … }`, where next() steps
// the line, the comparison is not always false. A call of a method on the
// same object or class, `$this->m()`, `self::m()`, `static::m()` or
// `parent::m()`, reads what the method's body writes (methodWrites): the
// properties of $this and the static properties it writes in any way,
// and, transitively, those the methods it calls on the same object or
// class write. For each, what the flow had decided of every path under
// the property no longer holds: its PHP type is the one its declaration
// gives (takeCertainty), and a test of its truthiness found nothing. Of
// the property itself, what the writes leave stands (writeLevel): a write
// under it leaves the object it holds, and an array not empty where only
// keys are written. The type the checker reads a value as stays what it
// was, and so does everything remembered elsewhere: only the certainty
// that decides a test goes, as for a value a docblock alone types.
//
// The summary holds properties only: no object paths, no parameters'
// properties, no aliases of $this, no closure the body creates, no method
// of another object. Where the method is not known, a library's, an
// abstract one, a generator's, one the checker does not resolve by name,
// nothing is taken away.

// writeLevel is how a method writes a property, the most a write of it
// does: each level keeps less of what was known of the property itself.
// What is under the property loses its certainty at every level.
const (
	// writesAppend appends to the property or reorders it into a list
	// (`$this->p[] = $x`, sort()): an array that was not empty is not
	// empty, a list a list.
	writesAppend = 1 + iota
	// writesKeys writes under the property and removes nothing: at a key
	// (`$this->p['k'] = $x`, asort()), to a member of the object it holds
	// (`$this->p->q = 1`), by reference: the object is the one it was, an
	// array that was not empty is not empty.
	writesKeys
	// writesUnder may remove what is under it, unset($this->p['k']): the
	// object is the one it was.
	writesUnder
	// writesWhole writes the property itself.
	writesWhole
)

// keepsList and keepsKeys are PHP's functions that, given an array by
// reference, leave it as an array not empty where it was one: the first
// make a list of it, or keep one a list (php run on a list, a map and the
// empty array: sort() and rsort() of a map give a list); the others keep
// its keys, so a list may not stay one. Any other function a property is
// given to by reference writes the property itself.
var (
	keepsList = map[string]bool{"sort": true, "rsort": true, "usort": true, "shuffle": true,
		"array_push": true, "array_unshift": true, "array_walk": true}
	keepsKeys = map[string]bool{"asort": true, "arsort": true, "uasort": true, "ksort": true,
		"krsort": true, "uksort": true, "natsort": true, "natcasesort": true}
)

// writeSet is a summary: for each property, by its id (methodWrites.id),
// the most a method writes it; lv[i] holds the properties written at a
// level above i. A union is a word-wise or.
type writeSet struct {
	lv [writesWhole][]uint64
}

func (s *writeSet) add(id, level int) {
	for i := 0; i < level; i++ {
		w := id / 64
		for len(s.lv[i]) <= w {
			s.lv[i] = append(s.lv[i], 0)
		}
		s.lv[i][w] |= 1 << (id % 64)
	}
}

func (s *writeSet) or(o *writeSet) {
	for i := range s.lv {
		for len(s.lv[i]) < len(o.lv[i]) {
			s.lv[i] = append(s.lv[i], 0)
		}
		for w, bits := range o.lv[i] {
			s.lv[i][w] |= bits
		}
	}
}

// level is the most the set writes the property id, 0 for not at all.
func (s *writeSet) level(id int) int {
	w, bit := id/64, uint64(1)<<(id%64)
	n := 0
	for i := range s.lv {
		if w < len(s.lv[i]) && s.lv[i][w]&bit != 0 {
			n = i + 1
		}
	}
	return n
}

func (s *writeSet) empty() bool {
	for _, w := range s.lv[0] {
		if w != 0 {
			return false
		}
	}
	return true
}

// writesKey is one method read in the class $this is an instance of (and
// static names) at run time: the methods its body calls on $this and
// static:: are resolved there.
type writesKey struct {
	meth *program.Method
	ctx  *program.Class
}

// writesNode is a method's summary as it is computed: what its own body
// writes, the methods it calls on the same object or class, and, once
// its strongly connected component is closed, all it writes (shared by
// the component, or the one callee's where it writes nothing itself).
type writesNode struct {
	own     *writeSet
	callees []writesKey
	index   int // Tarjan's visit order, from 1; 0 unvisited
	low     int
	onStack bool
	done    bool
	all     *writeSet
}

// bodyWrites is what a method body writes and calls, read once per
// declaration: the instance properties of $this it writes, by name, the
// static properties, the methods it calls on $this, self, static or
// parent; each write with its level.
type bodyWrites struct {
	props   map[string]int
	statics []staticWrite
	calls   []ownCall
}

// staticWrite is a static property written: through self, static or
// parent (kind), or of a class named (class).
type staticWrite struct {
	kind  string
	class *program.Class
	name  string
	level int
}

// ownCall is a call of a method on the same object or class, kind
// "this", "self", "static" or "parent".
type ownCall struct {
	kind string
	name string
	args *ast.ArgList
}

// methodWrites holds the summaries, per method and class, the bodies read
// and the ids of the properties.
type methodWrites struct {
	nodes  map[writesKey]*writesNode
	bodies map[*ast.MethodDecl]*bodyWrites
	ids    map[string]int
	next   int
	stack  []*writesNode
}

// id is the number of a property's key: "->name" for an instance
// property, "->name@class" for a private one, "class::$name" for a
// static one (propertyKey).
func (w *methodWrites) id(key string) int {
	if id, ok := w.ids[key]; ok {
		return id
	}
	id := len(w.ids)
	w.ids[key] = id
	return id
}

// propertyKey names a property as a summary does: a static one and a
// private one by the class that declares it (a trait's, for one a class
// has from a trait, which the trait's body and the classes using it
// spell differently), any other instance property by its name, which
// whatever class the object is of has.
func propertyKey(pr *program.Property, name string) string {
	if pr == nil || !pr.Static && pr.Vis != program.Private {
		return "->" + name
	}
	decl := pr.Class
	if pr.FromTrait != nil {
		decl = pr.FromTrait
	}
	if pr.Static {
		return strings.ToLower(decl.Name) + "::$" + pr.Name
	}
	return "->" + name + "@" + strings.ToLower(decl.Name)
}

// instanceKey is the key of `$this->name` in the body of a method of
// class scope: its own private property, else the property of that name
// of whatever class the object is of.
func instanceKey(scope *program.Class, name string) string {
	if pr := scope.FindProperty(name); pr != nil && !pr.Static && pr.Vis == program.Private && pr.Class == scope {
		return propertyKey(pr, name)
	}
	return "->" + name
}

// methodWrites is what a call of m on an object of class ctx (or on ctx
// for a static method) writes of the object and of the static
// properties. Nil where m is not a method of the project with a body
// that runs at the call: its call is taken to write nothing.
//
// The summaries form a graph through the calls; each strongly connected
// component writes the union of what its members write and of what the
// components it calls write (Tarjan), so that what a method writes does
// not depend on which method of a recursion was read first.
func (c *Checker) methodWrites(m *program.Method, ctx *program.Class) *writeSet {
	n := c.writesNodeOf(writesKey{m, ctx})
	if n == nil {
		return nil
	}
	if !n.done {
		c.connect(n)
	}
	return n.all
}

// writesNodeOf is the node of a method read in a class, made on first
// use; nil for a method whose body is not the project's, or is a
// generator's, which runs when the generator is iterated.
func (c *Checker) writesNodeOf(k writesKey) *writesNode {
	if k.meth == nil || k.ctx == nil || k.meth.Magic || k.meth.Abstract || k.meth.Decl == nil || !k.meth.Decl.HasBody || k.meth.Class == nil {
		return nil
	}
	owner := k.meth.Class
	if k.meth.FromTrait != nil {
		owner = k.meth.FromTrait
	}
	if owner.File == nil || !owner.File.Checked {
		return nil
	}
	if c.writes == nil {
		c.writes = &methodWrites{nodes: map[writesKey]*writesNode{}, bodies: map[*ast.MethodDecl]*bodyWrites{}, ids: map[string]int{}}
	}
	if n, ok := c.writes.nodes[k]; ok {
		return n
	}
	if bodyHasYield(k.meth.Decl.Body) {
		c.writes.nodes[k] = nil
		return nil
	}
	n := &writesNode{own: &writeSet{}}
	c.writes.nodes[k] = n
	// self and parent name the class the method is a member of (a trait's
	// method copied into a class is that class's); static and $this the
	// class it runs for.
	lexical := k.meth.Class
	add := func(b *bodyWrites) {
		for name, level := range b.props {
			n.own.add(c.writes.id(instanceKey(lexical, name)), level)
		}
		for _, w := range b.statics {
			cl := w.class
			switch w.kind {
			case "self":
				cl = lexical
			case "static":
				cl = k.ctx
			case "parent":
				cl = lexical.ParentClass()
			}
			if cl == nil {
				continue
			}
			if pr := cl.FindProperty(w.name); pr != nil && pr.Static {
				n.own.add(c.writes.id(propertyKey(pr, w.name)), w.level)
			}
		}
	}
	body := c.readBody(k.meth, owner)
	add(body)
	var x *fnCtx
	for _, call := range body.calls {
		var callee *program.Method
		switch call.kind {
		case "this", "static":
			// A private method of the class the body is declared in is
			// that class's own, whatever class the object is of.
			if own := lexical.FindMethod(call.name); call.kind == "this" && own != nil && own.Vis == program.Private && own.Class == lexical {
				callee = own
			} else {
				callee = k.ctx.FindMethod(call.name)
			}
		case "self":
			callee = lexical.FindMethod(call.name)
		case "parent":
			if pc := lexical.ParentClass(); pc != nil {
				callee = pc.FindMethod(call.name)
			}
		}
		if callee == nil {
			continue
		}
		// A property given to a parameter the callee takes by reference
		// is written where it is given, whatever the callee's body is.
		if slices.ContainsFunc(callee.Params, func(p *program.Param) bool { return p.ByRef }) {
			if x == nil {
				x = c.newCtx(owner.File, owner.Scope, lexical, k.meth.Static)
			}
			given := &bodyWrites{props: map[string]int{}}
			x.byRefTargets(call.args, callee.Params, "", given)
			add(given)
		}
		n.callees = append(n.callees, writesKey{callee, k.ctx})
	}
	return n
}

// connect closes the strongly connected component of n (Tarjan's
// algorithm): every node it reaches is done once it returns.
func (c *Checker) connect(n *writesNode) {
	w := c.writes
	w.next++
	n.index, n.low = w.next, w.next
	w.stack = append(w.stack, n)
	n.onStack = true
	for _, k := range n.callees {
		m := c.writesNodeOf(k)
		switch {
		case m == nil || m.done:
		case m.index == 0:
			c.connect(m)
			n.low = min(n.low, m.low)
		case m.onStack:
			n.low = min(n.low, m.index)
		}
	}
	if n.low != n.index {
		return
	}
	var scc []*writesNode
	for {
		m := w.stack[len(w.stack)-1]
		w.stack = w.stack[:len(w.stack)-1]
		m.onStack = false
		scc = append(scc, m)
		if m == n {
			break
		}
	}
	// What the component calls outside it, each callee's set once.
	var out []*writeSet
	for _, m := range scc {
		for _, k := range m.callees {
			if callee := c.writesNodeOf(k); callee != nil && callee.done && !slices.Contains(out, callee.all) {
				out = append(out, callee.all)
			}
		}
	}
	all := &writeSet{}
	ownWrites := false
	for _, m := range scc {
		if !m.own.empty() {
			all.or(m.own)
			ownWrites = true
		}
	}
	switch {
	case !ownWrites && len(out) == 1:
		all = out[0] // a method that only calls another writes what it writes
	default:
		for _, o := range out {
			all.or(o)
		}
	}
	for _, m := range scc {
		m.all, m.done = all, true
	}
}

// readBody reads a method's body, once per declaration, for the
// properties it writes and the methods it calls on the same object or
// class. A closure, an arrow function, a function or a class declared in
// it is not read: what it does, it does when it runs.
func (c *Checker) readBody(m *program.Method, owner *program.Class) *bodyWrites {
	if b, ok := c.writes.bodies[m.Decl]; ok {
		return b
	}
	b := &bodyWrites{props: map[string]int{}}
	c.writes.bodies[m.Decl] = b
	x := c.newCtx(owner.File, owner.Scope, owner, m.Static)
	// assigned is a value written into the target; write, any other write
	// of it: unset(), a reference taken.
	assigned := func(e ast.Expr) { x.noteWrite(e, "=", b) }
	var targets func(e ast.Expr)
	targets = func(e ast.Expr) {
		if lit, ok := unparen(e).(*ast.ArrayLit); ok {
			for _, it := range lit.Items {
				if it != nil {
					targets(it.Value)
				}
			}
			return
		}
		assigned(e)
	}
	visit := func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Closure, *ast.ArrowFunc, *ast.FunctionDecl, *ast.ClassDecl:
			return false
		case *ast.Assign:
			if n.ByRef {
				x.noteWrite(n.Target, "&", b)
				x.noteWrite(n.Value, "&", b)
			} else {
				targets(n.Target)
			}
		case *ast.IncDec:
			assigned(n.Expr)
		case *ast.Unset:
			for _, v := range n.Vars {
				x.noteWrite(v, "unset", b)
			}
		case *ast.Foreach:
			if n.Key != nil {
				targets(n.Key)
			}
			targets(n.Value)
			if n.ByRef {
				x.noteWrite(n.Expr, "&", b)
			}
		case *ast.ArrayItem:
			if n.ByRef {
				x.noteWrite(n.Value, "&", b)
			}
		case *ast.MethodCall:
			if v, ok := unparen(n.Object).(*ast.Variable); ok && v.Name == "this" {
				if name, ok := identName(n.Name); ok && n.Args != nil && !n.Args.Closure() {
					b.calls = append(b.calls, ownCall{"this", name, n.Args})
				}
			}
		case *ast.StaticCall:
			name, ok := identName(n.Name)
			cn, isName := n.Class.(*ast.Name)
			if !ok || !isName || n.Args == nil || n.Args.Closure() {
				return true
			}
			if kind := specialClassName(cn); kind != "" {
				b.calls = append(b.calls, ownCall{kind, name, n.Args})
				return true
			}
			if cl := x.p().Class(x.res.ClassName(cn)); cl != nil {
				if callee := cl.FindMethod(name); callee != nil {
					x.byRefTargets(n.Args, callee.Params, "", b)
				}
			}
		case *ast.Call:
			if name, ok := n.Callee.(*ast.Name); ok && n.Args != nil && !n.Args.Closure() {
				if fn := x.lookupFunction(name); fn != nil {
					fn.Signature()
					fname := ""
					if isStubFile(fn.File) {
						fname = strings.ToLower(fn.Name)
					}
					x.byRefTargets(n.Args, fn.Params, fname, b)
				}
			}
		case *ast.New:
			if cn, ok := n.Class.(*ast.Name); ok && n.Args != nil && specialClassName(cn) == "" {
				if cl := x.p().Class(x.res.ClassName(cn)); cl != nil {
					if ctor := cl.FindMethod("__construct"); ctor != nil {
						x.byRefTargets(n.Args, ctor.Params, "", b)
					}
				}
			}
		}
		return true
	}
	for _, s := range m.Decl.Body {
		ast.Inspect(s, visit)
	}
	return b
}

// noteWrite records on b the property a write target is in, `$this->p`,
// under `$this->p['k']` or `$this->p->q`, or a static property, with the
// level of the write: how is "=" for a value assigned, "unset", "&" for
// a reference taken or an argument by reference, or the name of PHP's
// function the property is given to by reference.
func (x *fnCtx) noteWrite(e ast.Expr, how string, b *bodyWrites) {
	// The level is decided by what stands between the target and the
	// property: nothing, an append right under it, a key, a member.
	var top ast.Expr // what is right under the property
	for {
		var next ast.Expr
		switch t := e.(type) {
		case *ast.Paren:
			e = t.Expr
			continue
		case *ast.Index:
			next = t.Array
		case *ast.PropertyFetch:
			if v, ok := unparen(t.Object).(*ast.Variable); !ok || v.Name != "this" {
				next = t.Object
				break
			}
			name, ok := identName(t.Name)
			if !ok {
				return
			}
			b.props[name] = max(b.props[name], writeLevelOf(how, top))
			return
		case *ast.StaticPropertyFetch:
			v, isVar := t.Name.(*ast.Variable)
			cn, isName := t.Class.(*ast.Name)
			if !isVar || !isName {
				return
			}
			w := staticWrite{kind: specialClassName(cn), name: v.Name, level: writeLevelOf(how, top)}
			if w.kind == "" {
				if w.class = x.p().Class(x.res.ClassName(cn)); w.class == nil {
					return
				}
			}
			b.statics = append(b.statics, w)
			return
		default:
			return
		}
		top, e = e, next
	}
}

// writeLevelOf is the level of a write of the kind how (noteWrite) of
// the target top stands for right under the property, nil for the
// property itself.
func writeLevelOf(how string, top ast.Expr) int {
	if top == nil {
		switch {
		case keepsList[how]:
			return writesAppend
		case keepsKeys[how]:
			return writesKeys
		}
		return writesWhole
	}
	switch {
	case how == "unset":
		return writesUnder
	case how == "=":
		if i, ok := top.(*ast.Index); ok && i.Index == nil {
			return writesAppend
		}
	}
	return writesKeys
}

// byRefTargets notes on b each argument given to a parameter taken by
// reference, fn the name of PHP's function called, if it is one.
func (x *fnCtx) byRefTargets(args *ast.ArgList, params []*program.Param, fn string, b *bodyWrites) {
	if args == nil {
		return
	}
	how := "&"
	if keepsList[fn] || keepsKeys[fn] {
		how = fn
	}
	for i, a := range args.Args {
		if a.Value == nil || a.Unpack {
			continue
		}
		var p *program.Param
		switch {
		case a.Name != nil:
			for _, q := range params {
				if q.Name == a.Name.Name {
					p = q
				}
			}
		case i < len(params):
			p = params[i]
		case len(params) > 0 && params[len(params)-1].Variadic:
			p = params[len(params)-1]
		}
		if p != nil && p.ByRef {
			x.noteWrite(a.Value, how, b)
		}
	}
}

// ownCallWrote takes away, after a call of a method on the same object or
// class (kind "this", "self", "static" or "parent"), what the flow had
// decided of the properties the method writes (methodWrites). The method
// is meth, found on cl, as the call resolved it; in a trait's body, it is
// the method of each class running the body.
func (x *fnCtx) ownCallWrote(env *state, kind, name string, cl *program.Class, meth *program.Method) {
	if x.class == nil || env.dead {
		return
	}
	var written []*writeSet
	if x.inTraitBody() {
		for _, u := range x.traitRunners(x.class) {
			var m *program.Method
			if kind != "parent" {
				m = u.FindMethod(name)
			} else if pc := u.ParentClass(); pc != nil {
				m = pc.FindMethod(name)
			}
			if s := x.c.methodWrites(m, u); s != nil && !s.empty() && !slices.Contains(written, s) {
				written = append(written, s)
			}
		}
	} else {
		ctx := x.class
		if kind == "this" && cl != nil {
			ctx = cl
		}
		if s := x.c.methodWrites(meth, ctx); s != nil && !s.empty() {
			written = append(written, s)
		}
	}
	if len(written) > 0 {
		x.takeCertainty(env, written)
	}
}

// rememberedOwnCall runs ownCallWrote for a call `$this->m()` whose
// result the flow remembers from an earlier test: the method runs again,
// though the result read is the one remembered.
func (x *fnCtx) rememberedOwnCall(e *ast.MethodCall, env *state) {
	v, ok := unparen(e.Object).(*ast.Variable)
	name, named := identName(e.Name)
	if !ok || v.Name != "this" || !named || e.Args.Closure() || x.class == nil {
		return
	}
	if x.inTraitBody() {
		x.ownCallWrote(env, "this", name, nil, nil)
		return
	}
	for _, cn := range types.ClassNames(x.thisType) {
		if cl := x.p().Class(cn); cl != nil {
			if m := cl.FindMethod(name); m != nil {
				x.ownCallWrote(env, "this", name, cl, m)
			}
		}
	}
}

// takeCertainty makes what the flow knows of each path under a written
// property as uncertain as a value a docblock alone types: its PHP type
// joins the one its declaration gives, and what a test of its truthiness
// found is gone. Of the property itself, written as a whole, the same;
// written under it, its PHP type joins what the write leaves of it
// (afterWrite), and a test of its truthiness finds what that type says.
// Its type stays.
func (x *fnCtx) takeCertainty(env *state, written []*writeSet) {
	type taken struct {
		key   string
		level int
		root  bool
	}
	var keys []taken
	for k := range env.paths {
		if keptKey(k) {
			continue
		}
		r, ok := propertyRoot(k)
		if !ok {
			continue
		}
		level := 0
		for _, id := range x.rootIDs(x.rootOf(r)) {
			for _, s := range written {
				level = max(level, s.level(id))
			}
		}
		if level > 0 {
			keys = append(keys, taken{k, level, r == k})
		}
	}
	// Each path is made uncertain by what is known of it and of the
	// object before it, which this changes for no other path: the order
	// does not matter.
	for _, w := range keys {
		k, level := w.key, w.level
		declared, ok := x.declaredPHP(env, k)
		found := 0
		for _, truth := range []int{1, -1} {
			fk := foundPathKey(k, truth)
			if f, has := env.paths[fk]; has {
				if types.Equal(f, env.paths[k]) {
					found = truth
				}
				delete(env.paths, fk)
			}
		}
		if !ok {
			continue
		}
		now, kept := env.paths[nativePathKey(k)]
		if !w.root || level == writesWhole {
			if !kept {
				now = env.paths[k]
			}
			if !kept || !types.Equal(now, declared) {
				env.keepNative(k, joinTypes(now, declared))
			}
			continue
		}
		// PHP's type of the property as it was, as phpType reads it.
		if !kept {
			if x.rootOf(k).certain {
				now = env.paths[k]
			} else {
				now = declared
			}
		}
		after := joinTypes(now, afterWrite(now, level))
		if !types.Equal(after, now) {
			env.keepNative(k, after)
		}
		// What a test of truthiness found stands where the write leaves
		// the value as the test found it; and a test the write leaves
		// decided is decided by the type the checker reads, as one that
		// found it so would be.
		t := env.paths[k]
		switch truth := truthOf(after); {
		case found != 0 && truthOf(afterWrite(t, level)) == found:
			env.paths[foundPathKey(k, found)] = t
		case truth != 0 && truth == truthOf(now) && !types.Equal(after, now):
			env.paths[foundPathKey(k, truth)] = t
		}
	}
}

// afterWrite is what a write under a property of PHP type t at level
// leaves of it: an array, null or false an array, not empty and a list
// as far as the level keeps it; a string a string; an object, a number,
// true and mixed what they were (a write under a number throws).
func afterWrite(t types.Type, level int) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		list := level == writesAppend
		switch m := m.(type) {
		case types.Array:
			list = list && m.List
		case types.Shape:
			list = list && (m.List || shapeIsList(m))
		case types.Null:
		case types.BoolLit:
			if m.V {
				return m
			}
		case types.Bool:
		case types.String, types.StringLit:
			return types.TString
		default:
			return m
		}
		a := types.Array{Key: types.TArrayKey, Value: types.TMixed, NonEmpty: level <= writesKeys}
		if list {
			a.Key, a.List = types.TInt, true
		}
		return a
	})
}

// propertyRoot is the property a path is or is under, `$this->p` for
// `$this->p['k']->q`, `self::$p` for `self::$p['k']`; false for a path
// that is no property's, a method's result among them.
func propertyRoot(k string) (string, bool) {
	if rest, found := strings.CutPrefix(k, "$this->"); found {
		if i := strings.IndexAny(rest, "-[("); i >= 0 {
			if rest[i] == '(' {
				return "", false // a method's result
			}
			return k[:len("$this->")+i], true
		}
		return k, true
	}
	i := strings.Index(k, "::$")
	if i <= 0 || strings.HasPrefix(k, "$") || strings.ContainsAny(k[:i], "([-'$") {
		return "", false
	}
	if j := strings.IndexAny(k[i+len("::$"):], "-[("); j >= 0 {
		return k[:i+len("::$")+j], true
	}
	return k, true
}

// rootInfo is what takeCertainty reads of a property path's root: the
// keys a summary may give the property (propertyKey), what PHP's
// declarations guarantee of it (declaredPHP), and whether PHP declares
// the type it is declared (certain), read once per root in a function's
// context; and the ids of its keys, as many as had one when the ids
// numbered idsAt.
type rootInfo struct {
	keys     []string
	declared types.Type
	certain  bool
	ids      []int
	idsAt    int
}

// rootIDs are the ids of r's keys, read again once a summary read since
// numbered more properties.
func (x *fnCtx) rootIDs(r *rootInfo) []int {
	if n := len(x.c.writes.ids); r.idsAt != n {
		r.ids, r.idsAt = r.ids[:0], n
		for _, k := range r.keys {
			if id, ok := x.c.writes.ids[k]; ok {
				r.ids = append(r.ids, id)
			}
		}
	}
	return r.ids
}

func (x *fnCtx) rootOf(root string) *rootInfo {
	if r, ok := x.roots[root]; ok {
		return r
	}
	r := &rootInfo{declared: types.TMixed, idsAt: -1}
	var prs []*program.Property
	key := func(k string) {
		if !slices.Contains(r.keys, k) {
			r.keys = append(r.keys, k)
		}
	}
	if name, ok := strings.CutPrefix(root, "$this->"); ok {
		scopes := []*program.Class{x.class}
		if x.inTraitBody() {
			scopes = append(scopes, x.traitRunners(x.class)...)
		}
		for _, s := range scopes {
			key(instanceKey(s, name))
		}
		r.declared = x.declaredMember(x.thisType, name)
		for _, cn := range types.ClassNames(x.thisType) {
			if cl := x.p().Class(cn); cl != nil {
				found, _, _ := x.classProperties(cl, name)
				prs = append(prs, found...)
			}
		}
	} else if cl, name, ok := x.staticRoot(root); ok {
		var out []types.Type
		for _, c := range cl {
			pr := c.FindProperty(name)
			if pr == nil || !pr.Static || pr.NativeType == nil {
				out = append(out, types.TMixed)
			} else {
				out = append(out, types.Erase(x.bindReceiver(pr.NativeType, types.Class{Name: c.Name}, pr.Class)))
			}
			if pr != nil && pr.Static {
				key(propertyKey(pr, name))
				prs = append(prs, pr)
			}
		}
		r.declared = types.MakeUnion(out...)
	}
	r.certain = len(prs) > 0
	for _, pr := range prs {
		if pr.NativeType == nil || !types.Equal(types.Erase(pr.NativeType), pr.Type) {
			r.certain = false
		}
	}
	if x.roots == nil {
		x.roots = map[string]*rootInfo{}
	}
	x.roots[root] = r
	return r
}

// staticRoot reads a static property path, `self::$p`, as the classes
// its class name may stand for and the property's name.
func (x *fnCtx) staticRoot(k string) ([]*program.Class, string, bool) {
	i := strings.Index(k, "::$")
	if i <= 0 || strings.HasPrefix(k, "$") || strings.ContainsAny(k[:i], "([-'$") {
		return nil, "", false
	}
	name := k[i+len("::$"):]
	if j := strings.IndexAny(name, "-[("); j >= 0 {
		name = name[:j]
	}
	spelled := k[:i]
	var out []*program.Class
	switch spelled {
	case "self", "static":
		out = append(out, x.class)
		if x.inTraitBody() {
			out = append(out, x.traitRunners(x.class)...)
		}
	case "parent":
		if x.inTraitBody() {
			for _, u := range x.traitRunners(x.class) {
				if pc := u.ParentClass(); pc != nil {
					out = append(out, pc)
				}
			}
		} else if pc := x.class.ParentClass(); pc != nil {
			out = append(out, pc)
		}
	default:
		// A path spells the class as written, lowercased, without a
		// leading `\`: either reading may be the one meant.
		parts := strings.Split(spelled, "\\")
		kind := ast.NameQualified
		if len(parts) == 1 {
			kind = ast.NameUnqualified
		}
		for _, nk := range []ast.NameKind{kind, ast.NameFullyQualified} {
			if cl := x.p().Class(x.res.ClassName(&ast.Name{Kind: nk, Parts: parts})); cl != nil {
				out = append(out, cl)
			}
		}
	}
	return out, name, len(out) > 0
}

// declaredPHP is what PHP's declarations alone guarantee of a path written
// or under one: the native type of a property, of the class the checker
// reads the object before it as, mixed where it declares none or the
// class is not known; mixed for an offset. False for a method's result,
// whose PHP type is its declaration's already.
func (x *fnCtx) declaredPHP(env *state, k string) (types.Type, bool) {
	if strings.HasSuffix(k, ")") {
		return nil, false
	}
	if strings.HasSuffix(k, "]") {
		return types.TMixed, true
	}
	if r, ok := propertyRoot(k); ok && r == k {
		return x.rootOf(k).declared, true
	}
	// `…->name`: the property of the object the path before it holds.
	end := len(k)
	for end > 0 && identByte(k[end-1]) {
		end--
	}
	if end < 2 || end == len(k) || k[end-2:end] != "->" {
		return types.TMixed, true
	}
	recv, ok := env.paths[k[:end-2]]
	if !ok {
		return types.TMixed, true
	}
	return x.declaredMember(recv, k[end:]), true
}

// identByte reports a byte of a PHP identifier.
func identByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 0x80
}

// declaredMember is the native type of the property name over every class
// of recv, bound to it; mixed where one of them declares none or is not
// known, null added where recv may be null.
func (x *fnCtx) declaredMember(recv types.Type, name string) types.Type {
	if recv == nil {
		return types.TMixed
	}
	var out []types.Type
	for _, m := range types.Members(types.StripNull(recv)) {
		var cn string
		switch c := m.(type) {
		case types.Class:
			cn = c.Name
		case types.Static:
			if c.Of != nil {
				cn = c.Of.Name
			}
		case types.This:
			if c.Of != nil {
				cn = c.Of.Name
			}
		}
		if cn == "" {
			return types.TMixed
		}
		cl := x.p().Class(cn)
		if cl == nil {
			return types.TMixed
		}
		cl.Signature()
		prs, _, _ := x.classProperties(cl, name)
		if len(prs) == 0 {
			return types.TMixed
		}
		for _, pr := range prs {
			if pr.NativeType == nil {
				return types.TMixed
			}
			out = append(out, types.Erase(x.bindReceiver(pr.NativeType, m, pr.Class)))
		}
	}
	if len(out) == 0 {
		return types.TMixed
	}
	if types.IsNullable(recv) {
		out = append(out, types.TNull)
	}
	return types.MakeUnion(out...)
}
