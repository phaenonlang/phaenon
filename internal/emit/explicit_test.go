package emit

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/phaenonlang/phaenon/internal/checker"
	"github.com/phaenonlang/phaenon/internal/lexer"
	"github.com/phaenonlang/phaenon/internal/linemap"
	"github.com/phaenonlang/phaenon/internal/program"
	"github.com/phaenonlang/phaenon/internal/types"
)

// explicitPrelude declares what the cases of TestExplicitTypeArgumentTags
// call.
const explicitPrelude = `type Odd = array{'*/': int|string};

final class Box<T> {
    __construct(public T $v) {}
}

final class SBox<T of string> {
    __construct(public T $v) {}
}

final class Plain {
    __construct(public int $v) {}
}

final class Pair<A, B> {
    __construct(public A $a, public B $b) {}
}

/**
 * @return Box<T>
 */
function wrap<T>(T $v): Box { return new Box($v); }

/**
 * @return Pair<A, B>
 */
function pair<A, B>(A $a, B $b): Pair { return new Pair($a, $b); }

/**
 * @return Pair<A, B>
 */
function spair<A, B of string>(A $a, B $b): Pair { return new Pair($a, $b); }

function plain(int $v): int { return $v; }

/**
 * @return T
 */
function same<T>(T $v): mixed { return $v; }

/**
 * @return Box<T>
 */
function &kept<T>(T $v): Box {
    static $b = null;
    $b = new Box($v);
    return $b;
}

final class Shadow<K> {
    __construct(public K $k) {}

    count<K>(list<K> $m): int => count($m);
}
`

// TestExplicitTypeArgumentTags holds the @var an explicit type argument
// gets to the checker's word for it (program.File.Explicit): a statement
// whose `new` or call the checker refused, a type argument or an argument
// the type argument does not take, gets none, and so does one the checker
// typed twice in two ways, and a call written without type arguments.
// Each case is compiled as the build does under --emit-on-error, which
// writes a file the checker refused.
func TestExplicitTypeArgumentTags(t *testing.T) {
	cases := []struct {
		name, body string
		errors     bool     // the checker refuses the case
		tags       []string // the tags written, in order
		next       string   // the line below the first tag, where it is not the statement
	}{
		{"accepted", `$b = new Box<string>(strtolower($s)); echo $b->v;`, false, []string{"/** @var \\Box<string> $b */"}, ""},
		{"accepted return", `return wrap<string>(strtolower($s));`, false, []string{"/** @var \\Box<string> */"}, ""},
		// Inferred without the type argument, the call is a Box<string>
		// too: the tag is written whatever PHPStan would infer.
		{"inferred alike", `$b = new Box<string>($s); echo $b->v;`, false, []string{"/** @var \\Box<string> $b */"}, ""},
		{"return inferred alike", `return wrap<string>($s);`, false, []string{"/** @var \\Box<string> */"}, ""},
		{"nested", `$b = wrap<Box<string>>(new Box<string>(strtolower($s))); echo $b->v->v;`, false, []string{"/** @var \\Box<\\Box<string>> $b */"}, ""},
		{"no type arguments", `$b = wrap(strtolower($s)); echo $b->v;`, false, nil, ""},
		{"too many", `$b = new Box<string, int>(strtolower($s)); echo $b->v;`, true, nil, ""},
		{"outside the bound", `$b = new SBox<int>(1); echo $b->v;`, true, nil, ""},
		{"not generic", `$b = new Plain<int>(1); echo $b->v;`, true, nil, ""},
		{"argument refused", `$b = new Box<int>(strtolower($s)); echo $b->v;`, true, nil, ""},
		{"call with too many", `$b = wrap<string, int>(strtolower($s)); echo $b->v;`, true, nil, ""},
		{"call argument refused", `$b = wrap<int>(strtolower($s)); echo $b->v;`, true, nil, ""},
		{"function not generic", `$b = plain<int>(1); echo $b;`, true, nil, ""},
		// The type argument nobody wrote is generalised, as PHPStan
		// generalises it, and kept under a scalar bound; A, written, is
		// what the call needs the tag for.
		{"inferred part generalised", `$p = pair<string>(strtolower($s), 'x'); echo $p->a, $p->b;`, false, []string{"/** @var \\Pair<string, string> $p */"}, ""},
		{"inferred part alike", `$p = pair<string>($s, 'x'); echo $p->a, $p->b;`, false, []string{"/** @var \\Pair<string, string> $p */"}, ""},
		{"literal kept under a scalar bound", `$p = spair<string>(strtolower($s), 'x'); echo $p->a, $p->b;`, false, []string{"/** @var \\Pair<string, 'x'> $p */"}, ""},
		// A shape's key written in an alias, and a literal kept under a
		// scalar bound, whose text would end the docblock.
		{"comment's end in a shape's key", `$b = new Box<Odd>(['*/' => 1]); echo $b->v['*/'];`, false, nil, ""},
		{"comment's end in a literal", `$p = spair<string>(strtolower($s), '*/'); echo $p->a, $p->b;`, false, nil, ""},
		// The loop's second pass infers B from a $v that the first pass
		// left an int: the checker gives the call two types, and the tag
		// could say only one.
		{"two passes, two types", `$v = 1;
    for ($i = 0; $i < 2; $i++) {
        $p = pair<string>(strtolower($s), $v);
        echo $p->a;
        $v = 'x';
    }`, false, nil, ""},
		// A class whose method declares its K again: PHPStan cannot
		// resolve the method's K once the class's is given.
		{"shadowed type parameter", `$sh = new Shadow<string>(strtolower($s)); echo $sh->k;`, false, nil, ""},
		// Only `$v = …;` is a statement a tag may stand above.
		{"compound assignment", "$t = 'a';\n    $t .= same<string>(strtolower($s)); echo $t;", false, nil, ""},
		{"reference assignment", "$r = &kept<string>(strtolower($s)); echo $r->v;", false, nil, ""},
		{"plain assignment of a call by reference", "$r = kept<string>(strtolower($s)); echo $r->v;", false, []string{"/** @var \\Box<string> $r */"}, ""},
		// The tag stands between the comments above the statement and the
		// statement, and an author's docblock above them is the
		// statement's still.
		{"comment above an assignment", "// a word\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, []string{"/** @var \\Box<string> $b */"}, "$b = new Box(strtolower($s)); echo $b->v;"},
		{"docblock above a comment", "/** @var Box<string> $b */\n    // a word\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, []string{"/** @var Box<string> $b */"}, "// a word"},
		// An ignore comment is the author's word on the line below it:
		// the tag goes above it, or a `return` gets none.
		{"ignore above an assignment", "// @phpstan-ignore argument.type\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, []string{"/** @var \\Box<string> $b */"}, "// @phpstan-ignore argument.type"},
		{"next-line ignore above an assignment", "// a word first\n    // @phpstan-ignore-next-line\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, []string{"/** @var \\Box<string> $b */"}, "// a word first"},
		{"Phaenon's ignore above an assignment", "// @phaenon-ignore-next-line\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, []string{"/** @var \\Box<string> $b */"}, "// @phaenon-ignore-next-line"},
		{"ignore on an assignment's line", "$b = new Box<string>(strtolower($s)); // @phpstan-ignore-line\n    echo $b->v;", false, []string{"/** @var \\Box<string> $b */"}, ""},
		{"ignore apart from an assignment", "// @phpstan-ignore-next-line\n\n    $b = new Box<string>(strtolower($s)); echo $b->v;", false, nil, ""},
		{"ignore above a return", "// @phpstan-ignore return.type\n    return wrap<string>(strtolower($s));", false, nil, ""},
		{"next-line ignore above a return", "// @phpstan-ignore-next-line\n    return wrap<string>(strtolower($s));", false, nil, ""},
		{"Phaenon's ignore above a return", "// @phaenon-ignore-next-line\n    return wrap<string>(strtolower($s));", false, nil, ""},
		{"ignore on a return's line", "return wrap<string>(strtolower($s)); // @phpstan-ignore-line", false, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := explicitPrelude + "\n/** @return Box<string>|null */\nfunction f(string $s): ?Box {\n    " + c.body + "\n    return null;\n}\n"
			p := program.New()
			if err := p.LoadStubs(); err != nil {
				t.Fatal(err)
			}
			f, err := p.AddFile("case.phn", []byte(src), lexer.ModePhaenon, true)
			if err != nil {
				t.Fatal(err)
			}
			var errs []string
			for _, d := range checker.New(p, checker.Options{}).Check() {
				if d.Severity == checker.Error {
					errs = append(errs, d.Code+" "+d.Message)
				}
			}
			if refused := len(errs) > 0; refused != c.errors {
				t.Fatalf("checker errors %v, want refused %v", errs, c.errors)
			}
			out, err := File([]byte(src), Options{SourceName: "case.phn", StrictTypes: true, Program: p, File: f})
			if err != nil {
				t.Fatal(err)
			}
			got := reVarTag.FindAllString(string(out), -1)
			for i := range got {
				got[i] = strings.TrimSpace(got[i])
			}
			if !slices.Equal(got, c.tags) {
				t.Errorf("tags %q, want %q\n%s", got, c.tags, out)
			}
			if c.next != "" {
				lines := strings.Split(string(out), "\n")
				i := slices.IndexFunc(lines, func(l string) bool { return reVarTag.MatchString(l) })
				if i < 0 || i+1 >= len(lines) || strings.TrimSpace(lines[i+1]) != c.next {
					t.Errorf("the line below the tag is not %q\n%s", c.next, out)
				}
			}
		})
	}
}

// reVarTag finds the one-line @var docblocks of an output.
var reVarTag = regexp.MustCompile(`(?m)^\s*/\*\* @var [^\n]*\*/$`)

// TestVarTagTypeRefuses holds the types varTagType gives no spelling,
// which no case of TestExplicitTypeArgumentTags reaches through the
// checker: a conditional type, which the checker resolves at a call with
// its type arguments known, and a type parameter, which a type argument
// written in a generic function holds.
func TestVarTagTypeRefuses(t *testing.T) {
	p := program.New()
	if err := p.LoadStubs(); err != nil {
		t.Fatal(err)
	}
	e := &emitter{opts: Options{Program: p}}
	box := func(a types.Type) types.Type {
		return types.Class{Name: "ArrayObject", Args: []types.Type{types.TInt, a}}
	}
	for name, typ := range map[string]types.Type{
		"conditional":    box(types.Conditional{ParamName: "flag", Target: types.TTrue, Then: types.TString, Else: types.TNull}),
		"type parameter": box(types.Param{Name: "T", Owner: "f"}),
	} {
		if got := e.varTagType(typ); got != "" {
			t.Errorf("%s: %q, want none", name, got)
		}
	}
	if got := e.varTagType(box(types.TString)); got != `\ArrayObject<int, string>` {
		t.Errorf("ArrayObject<int, string>: %q", got)
	}
}

// TestExplicitTagCost compiles testdata/certainty/explicit.phn and holds
// the output to explicit.php beside it (PHAENON_UPDATE=1 rewrites it):
// what a tag costs, line by line. Each line's `// ` comment says, in parts
// separated by `;`, what the checker reports there (`phn:` its codes),
// and, with PHAENON_PHPSTAN, what PHPStan at level max with
// treatPhpDocTypesAsCertain off, as the parity run reads code, reports on
// the output (`kept:`), and what it reports only on the output without
// its tags (`lost:` where the checker reports a finding of its own on the
// line, `alone:` where it reports none: PHPStan's alone, which the tag
// takes away). A line without such a comment has nothing reported.
func TestExplicitTagCost(t *testing.T) {
	path := filepath.Join("testdata", "certainty", "explicit.phn")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p := program.New()
	if err := p.LoadStubs(); err != nil {
		t.Fatal(err)
	}
	f, err := p.AddFile(path, src, lexer.ModePhaenon, true)
	if err != nil {
		t.Fatal(err)
	}
	checked := map[int][]string{}
	for _, d := range checker.New(p, checker.Options{}).Check() {
		checked[d.Line] = append(checked[d.Line], d.Code)
	}
	got, err := File(src, Options{SourceName: path, StrictTypes: true, Program: p, File: f})
	if err != nil {
		t.Fatal(err)
	}
	wantPath := strings.TrimSuffix(path, ".phn") + ".php"
	if os.Getenv("PHAENON_UPDATE") != "" {
		os.WriteFile(wantPath, got, 0o644)
	}
	if want, _ := os.ReadFile(wantPath); string(got) != string(want) {
		t.Errorf("output differs from %s (PHAENON_UPDATE=1 to rewrite):\n%s", wantPath, got)
	}
	want := map[int]map[string][]string{} // line → part → codes or identifiers
	for i, line := range strings.Split(string(src), "\n") {
		at := strings.LastIndex(line, "// ")
		if at < 0 || strings.HasPrefix(line, "//") {
			continue
		}
		for _, part := range strings.Split(line[at+3:], ";") {
			key, list, ok := strings.Cut(strings.TrimSpace(part), ": ")
			if !ok || !slices.Contains([]string{"phn", "kept", "lost", "alone"}, key) {
				continue
			}
			if want[i+1] == nil {
				want[i+1] = map[string][]string{}
			}
			for _, x := range strings.Split(list, ",") {
				want[i+1][key] = append(want[i+1][key], strings.TrimSpace(x))
			}
		}
	}
	lines := func(m map[int][]string) []int {
		var ls []int
		for l := range m {
			ls = append(ls, l)
		}
		for l := range want {
			ls = append(ls, l)
		}
		slices.Sort(ls)
		return slices.Compact(ls)
	}
	same := func(a, b []string) bool {
		a, b = slices.Clone(a), slices.Clone(b)
		slices.Sort(a)
		slices.Sort(b)
		return slices.Equal(a, b)
	}
	for _, l := range lines(checked) {
		if !same(checked[l], want[l]["phn"]) {
			t.Errorf("line %d: the checker reports %v, want %v", l, checked[l], want[l]["phn"])
		}
		if len(want[l]["lost"]) > 0 && len(want[l]["phn"]) == 0 {
			t.Errorf("line %d: lost where the checker reports nothing: alone", l)
		}
		if len(want[l]["alone"]) > 0 && len(want[l]["phn"]) > 0 {
			t.Errorf("line %d: alone where the checker reports %v: lost", l, want[l]["phn"])
		}
	}
	if !reVarTag.Match(got) {
		t.Errorf("no tag written:\n%s", got)
	}
	phpstan := os.Getenv("PHAENON_PHPSTAN")
	if phpstan == "" {
		t.Skip("PHAENON_PHPSTAN not set")
	}
	m, err := linemap.Find(got)
	if err != nil || m == nil {
		t.Fatalf("no line map: %v", err)
	}
	tagged := phpstanLines(t, phpstan, got, m)
	// Each tag's line left blank: the lines, and the map, stay.
	untagged := phpstanLines(t, phpstan, reVarTag.ReplaceAll(got, nil), m)
	for _, l := range lines(untagged) {
		var only []string
		for _, id := range untagged[l] {
			if !slices.Contains(tagged[l], id) {
				only = append(only, id)
			}
		}
		if !same(tagged[l], want[l]["kept"]) {
			t.Errorf("line %d: PHPStan reports %v with the tags, want %v", l, tagged[l], want[l]["kept"])
		}
		if lost := append(slices.Clone(want[l]["lost"]), want[l]["alone"]...); !same(only, lost) {
			t.Errorf("line %d: PHPStan reports %v without the tags only, want %v", l, only, lost)
		}
	}
	for _, l := range lines(tagged) {
		if _, ok := untagged[l]; !ok && !same(tagged[l], want[l]["kept"]) {
			t.Errorf("line %d: PHPStan reports %v with the tags, want %v", l, tagged[l], want[l]["kept"])
		}
	}
}

// phpstanLines runs PHPStan at level max with treatPhpDocTypesAsCertain
// off on the compiled file out and gives the identifiers it reports by
// source line, read through the line map m.
func phpstanLines(t *testing.T, phpstan string, out []byte, m *linemap.Map) map[int][]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "explicit.php"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "phpstan.neon")
	if err := os.WriteFile(cfg, []byte("parameters:\n    level: max\n    treatPhpDocTypesAsCertain: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := exec.Command(phpstan, "analyse", "--no-progress", "--error-format=json", "-c", cfg, filepath.Join(dir, "explicit.php")).Output() // status 1: findings
	var report struct {
		Files map[string]struct {
			Messages []struct {
				Line       int    `json:"line"`
				Identifier string `json:"identifier"`
			} `json:"messages"`
		} `json:"files"`
	}
	if err := json.Unmarshal(res, &report); err != nil {
		t.Fatalf("phpstan output: %v\n%s", err, res)
	}
	found := map[int][]string{}
	for _, file := range report.Files {
		for _, msg := range file.Messages {
			line, _ := m.Forward(msg.Line)
			found[line] = append(found[line], msg.Identifier)
		}
	}
	return found
}
