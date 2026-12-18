package checker

import (
	"slices"
	"testing"

	"github.com/phaenonlang/phaenon/internal/lexer"
)

// TestFinallyWritesGlobals: a finally block that names $GLOBALS may write
// any variable of the file's top level, so the variables after the try
// statement take what the block left (writesUnnamed), and the null the
// block wrote into $second is still a possible value. PHPStan keeps the
// narrowing there, so the finding is the checker's alone, and the corpus,
// which holds each finding to PHPStan's, has no place for it. The block
// that names no variable keeps what the try body found of $first.
func TestFinallyWritesGlobals(t *testing.T) {
	src := `function fetch(int $m): ?string
{
    return $m > 0 ? 'text' : null;
}

function cleanup(): void
{
}

$first = fetch(1);
try {
    if ($first === null) {
        exit(1);
    }
} finally {
    cleanup();
}
echo strtoupper($first);

$second = fetch(1);
try {
    if ($second === null) {
        exit(1);
    }
} finally {
    $GLOBALS['second'] = null;
}
echo strtoupper($second);
`
	p := newProgram(t)
	if _, err := p.AddFile("globals.phn", []byte(src), lexer.ModePhaenon, true); err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, d := range New(p, Options{}).Check() {
		if d.Code == P2103.ID {
			lines = append(lines, d.Line)
		}
	}
	if want := []int{28}; !slices.Equal(lines, want) {
		t.Errorf("P2103 on lines %v, want %v (only after the block that names $GLOBALS)", lines, want)
	}
}
