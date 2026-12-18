# Phaenon — agent guide

Phaenon is a typed dialect of PHP 8.5+ that compiles to idiomatic PHP ("TypeScript for PHP"):
the `.phn` sources of a Composer project compile into a sibling output directory (`src/` →
`.src/`, named in `phaenon.json`) holding the PHP you would have written by hand. That output
depends on nothing but PHP (`../design/roadmap.md` D24): the compiler adds the header,
`declare(strict_types=1)`, docblocks, and PHP's own functions and classes where the source used
a construct it lowers, and never a call into a package. Phaenon adds types and the spelling of
declarations, never an operation PHP lacks (D26): a type test is PHP's own, a method is declared
without a keyword (D27). The type checker is the product. This repository is the compiler, `phn`,
written in Go. Alpha (`../design/roadmap.md` D31); MIT-licensed; GitHub org `phaenonlang`.

**This repository is the entry point for agents.** Start here; the map below says where everything
else lives. The language design and every decision are in the `design` repository. Milestone
history, the dogfood notes and the rest of the project's working memory are the maintainers' local
working notes, not part of this repository: what a change needs is here, in `../design` and in the
README.

## Org map

The other repositories are sibling checkouts beside this one, reached as `../<name>`.

| Repo | Path | Remote | Holds | Build / test |
|---|---|---|---|---|
| **phaenon** | `.` | `phaenonlang/phaenon` | The compiler `phn`: lexer, parser, checker, emitter, migrate; embedded PHP signatures | [Build and test](#build-and-test) |
| **design** | `../design` | `phaenonlang/design` | The language design and every decision: `language-overview.md` (scope), `generics.md` (decisions §11), `checker.md` (decisions §9, open §10), `roadmap.md` (decisions D1–D8, milestones M0–M7, working method §4) | Markdown only |
| **debug** | `../debug` | `phaenonlang/debug` | The package `phaenon/debug` (`phaenon/runtime` until 0.3): `Phaenon\Debug`, the line map reader (`LineMap`), a Monolog processor and a Sentry integration that point production errors at `.phn` positions (`../design/line-map.md` §4.3, L6); opt-in, suggested by the plugin and never called by compiled code (`../design/tooling.md` T16); `src/` is compiled from `stdlib/runtime/**/*.phn` | `composer install`, `composer test`, `composer stan` |
| **jetbrains** | `../jetbrains` | `phaenonlang/jetbrains` | PhpStorm plugin: `.phn` read as PHP code without the open tag (Kotlin, Gradle); `phn lsp`'s diagnostics and build on save; Reformat Code ends with `phn fmt --stdin` | `./gradlew test` (`PHAENON_PHN=bin/phn` of this repo for the layout tests), `./gradlew buildPlugin` |
| **vscode** | `../vscode` | `phaenonlang/vscode` | VS Code extension (TypeScript): the TextMate grammar, `source.php` plus injections for Phaenon's syntax (the PhpStorm plugin's TextMate bundle copies it); one `phn lsp` per project with §6.1's whole list; build, check and watch as tasks; `phn trace` of the selection or the terminal | `npm install`, `npm test` (`PHAENON_TREES` for whole trees), `PHAENON_PHN=../phaenon/bin/phn npm run test:e2e`, `npm run package` (`.vsix`) |
| **website** | `../website` | `phaenonlang/website` | phaenon.dev: the landing page, the playground and the compiler's release binaries as public, immutable downloads under `/releases/{version}/{file}` (`tooling.md` §3.2), uploaded from each release once `release.yml` sends it the tag | its README |
| **php-src** | `../php-src` | a read-only clone of `php/php-src` beside this repository | **Read-only reference.** The scanner and grammar the lexer and parser port, the `.phpt` corpus of the conformance suite, the source of `stdlib/php-src` | Never modify, build or change its git state |

**Dogfood.** The language is developed against the Tequila Platform's PHP codebase
([tequila.dev](https://tequila.dev)) as its dogfood, from the libraries to the services: a feature
is done when a dogfood codebase's own suite, PHPStan and coding-style checks pass on its compiled
output. `../design/roadmap.md` §3 names the milestones and what each one brings onto Phaenon.

## Where to look things up

| Question | Look in |
|---|---|
| What the language is, and will be | `../design/language-overview.md`, then the feature's doc (`functions.md` for methods without a keyword and closures in constant expressions) |
| Why something is the way it is | The decision sections: `roadmap.md` §1, `checker.md` §9, `generics.md` §11 — they win over the draft text above them |
| Milestone status and what is next | `../design/roadmap.md` §3 |
| Open questions and deferred work | `../design/roadmap.md` §6, `checker.md` §10, `tooling.md` §13; the repository's issues |
| Every `PHAENON_*` test variable | [Test variables](#test-variables) |
| A diagnostic code | `internal/checker/codes.go` |
| A finding's kind: language rule, parity finding or extra check | `internal/checker/kinds.go` for the codes that are language rules as a whole; otherwise the place that reports it (`report`, `reportExtra`), and for an extra check the proof it rests on (`internal/checker/extra.go`); `../design/roadmap.md` D33, `../design/checker.md` §9 |
| The release a `phaenon.json` key came in | `keyReleases` in `cmd/phn/conflict.go`: a new key is added there too, `earlierReleases` extended to the last release without it (`TestKeyReleases`) and `composer.json`'s alias of `dev-main` moved to the key's release line (`TestBranchAliasCoversTheKeys`) |
| What PHP does | `php` itself (the oracle), then `../php-src` |
| A PHP function's signature | `stdlib/php-src/**/*.stub.php`, refined by `stdlib/overlay/` |

## This repository

```text
cmd/phn/              CLI: build, check, fix, fmt, lsp, watch, migrate, stdlib, trace, lex, print
cmd/phn-wasm/         the compiler for WebAssembly (js/wasm only): globalThis.phaenon.compile for phaenon.dev's playground
internal/token        token set: PHP 8.5's plus Phaenon's, named like token_name()
internal/lexer        hand-written port of zend_language_scanner.l; lossless
internal/ast          typed node families; Phaenon constructs are additions to the PHP tree
internal/parser       recursive descent, Pratt expressions (precedence from zend_language_parser.y); methods without a keyword by position, the withdrawn spellings (withdrawn.go), Phaenon's words written in another case than lower (words.go, D30)
internal/printer      AST → canonical PHP, token-faithful round trip
internal/docblock     PHPDoc tags and the PHPStan/Psalm type grammar
internal/types        the type lattice (PHPStan semantics): subtyping, narrowing, printing
internal/program      program model: project files, Composer vendor code (lazy), stubs + overlay
internal/checker      the type checker behind `phn check`; a withdrawn is/as reported as P1001 with the PHP test phn fmt writes for it (typetest.go); each finding's kind, and the extra checks `"extra-checks": false` leaves out (kinds.go), with what proves one (extra.go)
internal/emit         patch-based emitter: PER Coding Style 3.0 layout of what it writes (D22), the line map; generics erasure, the `public function` of a method head, the @var that says an erased explicit type argument to PHPStan (explicit.go)
internal/linemap      the `// phaenon-map v1 …` comment every compiled file ends with: parse, write, lookups
internal/format       `phn fmt`'s first layer: the withdrawn spellings rewritten and Phaenon's words written in lower case (respell.go), Phaenon's layout (spaces for tabs, migrate's braces and docblocks, the spacing of Phaenon's syntax)
internal/tabs         the tabs Phaenon forbids (D21: outside strings and comments' text), found for P1005 and replaced by migrate and fmt
internal/lsp          `phn lsp`: JSON-RPC on stdio, a program per check (parsed trees shared), hover, definition, completion, build on save
internal/fix          `phn fix`: a PHP tool's changes of the outputs carried back to the sources through the emitter's verbatim spans
internal/trace        `phn trace`: positions in compiled files → `.phn` positions, in text, GitHub workflow commands and CI reports (Checkstyle, JUnit, Clover, Cobertura)
internal/migrate      .php → .phn: tag stripping, generic docblocks lifted into syntax, `function` lifted off methods
internal/playground   one file checked and compiled in memory, the embedded stdlib alone: what cmd/phn-wasm answers (design/tooling.md §3.6)
internal/semver       Composer's versions and version constraints, read as composer/semver reads them or refused: whether a release satisfies a `conflict` (design/tooling.md §3.7)
internal/conformance  suites over the php-src corpus with `php` as the oracle
stdlib/               embedded: php-src stubs, Phaenon's overlay, the phaenon/debug sources (runtime/**/*.phn);
                      suggested/: the Monolog and Sentry API the Debug integrations are checked against, loaded only by the stdlib's own programs
stdlib/gen            generator of stdlib/php-src (the newest release branch's stubs), versions_gen.go (the release each symbol came in) and constants.php
internal/distribution tests of the phaenon/phn Composer plugin under a real Composer (PHAENON_COMPOSER)
composer/             the phaenon/phn Composer plugin (PHP): the pinned binary, vendor/bin/phn, the builds at the autoload dump, the presence of the outputs an installed package commits (ProjectFile.php, its reader of phaenon.json's roots and committed), the removal of what an earlier build left in a committed root (EarlierBuild.php); composer.json at the root, .gitattributes keeps the dist to it
tools/release         the release assets: reproducible builds for five platforms and the playground's phn.wasm.gz + wasm_exec.js, their checksums in composer/checksums.json
.github/workflows     CI; the PR semantics gate (.github/scripts); release-please's release PR, pinned by release-checksums.yml, published when merged (design/tooling.md §3.2)
```

## Build and test

```sh
go build -o bin/phn ./cmd/phn      # bin/ is gitignored; or `go run ./cmd/phn <command> …`
go test ./...                      # unit and golden tests; suites below skip without their variable

PHAENON_PHP_SRC=/path/to/php-src go test ./internal/conformance/
PHAENON_PHP_SRC=/path/to/php-src-8.6 PHAENON_PHP=/path/to/php8.6 \
  go test ./internal/conformance/                                      # a release branch's corpus under its php
PHAENON_EXEC=1 PHAENON_PHP_SRC=/path/to/php-src \
  go test ./internal/conformance/ -run Execution -timeout 30m          # ≈2.5 min per suite
PHAENON_PHPSTAN=/path/to/phpstan \
  go test ./internal/checker ./internal/emit                           # PHPStan level max on goldens
PHAENON_UPDATE=1 go test ./internal/emit                               # rewrite emitter goldens
PHAENON_PHP86=/path/to/php8.6 go test ./internal/emit                  # goldens compiled for 8.6: php -l, loading, behaviour
go generate ./stdlib                                                   # refresh stubs + version table from the php-src clone
PHAENON_COMPOSER=$(which composer) go test ./internal/distribution     # the Composer plugin under a real Composer
PHAENON_COMPOSER=$(which composer) go test ./internal/semver           # the constraint vectors, asked of Composer's own reader
GOOS=js GOARCH=wasm go build -o bin/phn.wasm ./cmd/phn-wasm            # the playground's compiler (tests: internal/playground)
```

A release branch's corpus is extracted from the clone, never checked out, so that the clone stays
read-only:

```sh
mkdir -p /path/to/php-src-8.6
git -C /path/to/php-src archive origin/PHP-8.6 -- ':(glob)**/*.phpt' ':(glob)**/*.inc' | tar -x -f - -C /path/to/php-src-8.6
```

`go generate ./stdlib` reads the clone `PHAENON_PHP_SRC` names, else `../php-src`, through `git
archive` only; `go run ./stdlib/gen -php /path/to/php8.6` also rewrites `stdlib/constants.php` from
a php of the newest release.

CI (`.github/workflows/ci.yml`) runs `gofmt -l`, `go vet` (native and wasm) and `go test ./...` with
PHP 8.5 and Composer on the runner; the suites gated by a variable skip there, while the plugin's
suite and the constraint vectors' run, `PHAENON_COMPOSER` naming the runner's Composer.

### Test variables

Without its variable a suite skips, so a green `go test ./...` says nothing about conformance or
PHPStan parity.

| Variable | Read by | Effect |
|---|---|---|
| `PHAENON_PHP_SRC` | `internal/conformance`; `TestFresh` (`stdlib/gen`) | Absolute path of a php-src tree (`/path/to/php-src`): the `.phpt` corpus, a clone or a release branch extracted as above; for `TestFresh`, the clone whose release branches the committed stubs and version table must match |
| `PHAENON_PHP` | `internal/conformance`; `TestPHPStanParity`, `TestRefusedByPHP` | The php taken as the oracle, `php` on `PATH` by default; the emit execution suite compiles for its release line, and an 8.6 here also serves the parity run's 8.6 goldens |
| `PHAENON_PHP86` | `TestGenerics` (emit), `TestLift` (migrate), `TestPHPStanParity`, `TestRefusedByPHP` | A PHP 8.6 (`/path/to/php8.6`): `php -l`, the loading and the behaviour of the outputs compiled for 8.6, and PHPStan on it for the goldens whose header says `// target: 8.6` |
| `PHAENON_EXEC` | `TestPrinterExecution`, `TestEmitExecution` | Any non-empty value runs the execution comparisons (≈2.5 min each; pass `-timeout 30m`) |
| `PHAENON_PHPT_FILTER` | `internal/conformance` | Only the `.phpt` paths containing this substring, e.g. `Zend/tests` |
| `PHAENON_SHOW_DIFFS` | printer round trip, execution suites | How many differences to print (default 25) |
| `PHAENON_SHOW_FALSE_ACCEPT` | `TestParserAgainstPHP` | Lists (up to 30) files PHP rejects but Phaenon parses |
| `PHAENON_PHPSTAN` | `TestPHPStanParity`, `TestRefusedByPHP` (checker), `TestGenerics` (emit) | Path to a PHPStan binary (`/path/to/phpstan`), run at level max with `treatPhpDocTypesAsCertain: false` (`../design/checker.md` §9); the checker's run holds the corpus to it in both directions, the extra checks' marks included, and with it the findings marked as code PHP refuses, which no ignore comment silences, to php |
| `PHAENON_UPDATE` | the emit, format, migrate and trace goldens; `TestComposerAgrees` (semver) | Rewrites the expected files from the current output; for the constraint vectors, their answers from Composer's |
| `PHAENON_GOLDEN` | `TestGolden` (checker) | Only the golden files whose name contains this substring |
| `PHAENON_COMPOSER` | `internal/distribution`; `TestComposerAgrees` (semver) | A composer binary: the `phaenon/phn` plugin runs under it in temporary projects that install it alone; one of them builds `phn` and runs what it compiles. The constraint vectors are asked of its composer/semver, in a script of a project that installs nothing |
| `PHAENON_COMPOSER_PROJECT` | `TestComposer` (program) | A Composer project to exercise the vendor reader on |
| `PHAENON_FMT_TREE` | `TestTree` (format) | Any Phaenon tree: each `.phn` must format, and to itself a second time (`-v` lists the files it would change) |
| `PHAENON_LINEMAP_TREE` | `TestLineMapTree` (emit) | Any Phaenon tree: `TestLineMapProperty`'s invariant over every `.phn` in it, and `TestOutputsDependOnPHPOnly`'s promise over every output (nothing under `Phaenon\`) |
| `PHAENON_LINEMAP_OUT` | `TestLineMapTree` (emit) | A directory the compiled files of that tree are written to |
| `PHAENON_LISTTYPES` | `TestListTypesMeasure` (`cmd/phn`) | Phaenon trees (each a `phaenon.json`'s directory, separated as `PATH` is) the `list-types` codemod is measured on |
| `PHAENON_LISTTYPES_MIN` | `TestListTypesMeasure` | The floor, in percent, of declarations that must come back as written or narrower (0 by default) |
| `PHAENON_LISTTYPES_FINDINGS` | `TestListTypesMeasure` | Lists the findings left with the codemod's types |
| `PHAENON_THROWS` | `TestThrowsMeasure` (`cmd/phn`) | Phaenon trees, as above, the `throws` rules are measured on (`../design/tooling.md` §8.3) |
| `PHAENON_THROWS_UNCHECKED` | `TestThrowsMeasure` | More unchecked exception classes, comma-separated |
| `PHAENON_THROWS_OWNED` | `TestThrowsMeasure` | Counts only the exception classes under these namespace prefixes, comma-separated |
| `PHAENON_THROWS_LIST` | `TestThrowsMeasure` | Lists every clause the own rule writes |
| `PHAENON_THROWS_FINDINGS` | `TestThrowsMeasure` | Lists the findings the clauses add |

The editor repositories read variables of their own (`PHAENON_PHN`, `PHAENON_TREES`, …): see the
org map above and their READMEs.

`phn` itself: `phn build|check|fix|fmt|lsp|watch|migrate|stdlib|trace|lex|print` — run `phn` without arguments for usage; the
README explains the Composer workflow and `phaenon.json` (roots → sibling output directories). Dogfood targets call `phn` from `PATH`, or, through the `phaenon/phn` plugin, this checkout's `bin/phn` (`go build -o bin/phn ./cmd/phn`; `PHN_BINARY` names another). `phn stdlib` writes the
debug package (`--out ../debug/src`) from `stdlib/runtime/**/*.phn` (a subdirectory there is
one in `src/`: `Debug/LineMap.phn` → `src/Debug/LineMap.php`); the test `TestDebugPackageFresh`
fails when the checkout is stale. It looks for the checkout beside the repository root
(`../../../debug` from its package) and skips when there is none, as in a git worktree kept
elsewhere: there, `phn stdlib --out ../debug/src --check` does the same check. `phn stdlib`
writes and checks the files that have a source and removes none: a source deleted here is deleted
from the package by hand.

## How work is done

- **Design doc → golden tests → implementation → PHPStan on the output → Tequila dogfood**, for
  every feature. A feature starts as a section in a `../design` doc and as golden tests that fail;
  it is done when the dogfood target's own suite passes on compiled output. The working method is
  `../design/roadmap.md` §4.
- **A milestone starts, and the roadmap's order changes, only on a maintainer's go-ahead.** Finish
  the current step, report, and wait for the choice.
- Weigh every choice against "can Tequila still run on it?": compatibility with Symfony, PHPStan,
  Composer and extensions is the hard constraint.
- For anything that is PHP, `php` is the oracle; for what Phaenon adds, golden files are.

## Conventions

### Go

- Standard library only: `go.mod` has no requirements. Adding one is the maintainers' decision.
- gofmt. A package's doc comment states what it is and its invariants (see `internal/lexer`,
  `internal/emit`); comments explain why, not what.
- Diagnostic codes are stable once published: `P1xxx` syntax and removed constructs, `P2xxx` types
  and flow, `P3xxx` generics, `P4xxx` interop. One mistake, one diagnostic.
- **Every finding has a kind** (`internal/checker/kinds.go`, `../design/roadmap.md` D33). A code
  that only Phaenon's source can draw is a language rule as a whole and goes into
  `languageRules`; any other goes into `placedCodes`, and each place that reports it says what the
  finding is: `report` for a parity finding, which PHP refuses or PHPStan reports on the output,
  `reportExtra` for an extra check (`TestEveryCodeHasAKind`). An extra check has to
  be true: a finding that claims what is false is a defect, fixed and never marked. **An extra
  check is a claim that PHPStan makes no such finding of the code and php runs it, and it needs
  proof at the place it is made** (`internal/checker/extra.go`). The checker's type of a value is none: PHPStan
  folds `strtolower('ABC')`, reads a constant's value, keeps forty literals apart where the
  lattice has an int, and inherits a docblock by routes the checker does not follow. Nor is
  anything the checker follows through the flow of a function: PHPStan learns of a value by
  more ways than that models. A proof is what PHPStan cannot know more about than the checker,
  by syntax alone: a declaration compared with a declaration; a literal; an **untouched
  parameter** (`internal/checker/untouched.go`), one declared by its function or method alone
  whose **only occurrence in the body is the read the finding is about** (typed by PHP alone
  where the claim is that PHPStan knows no value). One occurrence leaves no other place where
  PHPStan could have learnt anything, of the variable or of an expression that holds it, which
  it remembers as well. Where that occurrence may stand is a default-deny list: a position is
  added to it with a PHPStan run of the finding there, a line in `TestUntouchedPositions` and
  one in `testdata/untouched.phn`; in doubt it stays off. A place that cannot prove it reports
  through `report`: the finding then stands in both modes, and costs a line in `checkerAlone`,
  never a finding the switch hides. Every place that may report an extra check is listed in
  `extraCheckSites` with its proof and with the rule PHPStan judges the place by, and
  `TestExtraCheckSites` fails for one that is not: a place PHPStan judges by a rule of its own,
  as it does the assignment of an offset, is no place for an extra check until a run of that
  rule says so. An extra check ends nothing that could find a parity
  finding: it returns no error type, stops no loop and sets no flag that a later check reads,
  or the extra checks off would hide code PHP refuses (`checkOverride`). The extra checks are left out at the end of
  `Checker.Check`, never where they are reported, so that a check with
  `Options.NoExtraChecks` is the check without it, less its extra checks; anything that reads
  the findings before they are returned comes before `settleExtraChecks`. A new extra check is a
  `feat` and comes in a minor release; closing a gap against PHPStan stays a `fix`.
- The emitter edits spans; plain PHP passes through byte for byte, but for the `public` a method
  without a visibility gets. What it writes or rewrites (the header, imports, docblocks, a
  method's `public function`, expression bodies, declaration braces, the closures of lowerings)
  is laid out as PER Coding Style 3.0 wants it (php-cs-fixer's `@PER-CS3x0`, design D22; an empty
  body `{}` stays as written), and every compiled file ends with a line map (`../design/line-map.md`): an edit is in place
  (its line breaks stand for the span's) or free (its own lines, holds in the map). The invariant
  is `TestLineMapProperty`: every source byte that reaches the output sits on a line whose forward
  lookup gives its source line. A position reported in compiled PHP goes through the map
  (`phn trace`), never by line number alone.
- Emitted PHP must pass `php -l`, load under php (which links the classes it declares) and pass
  PHPStan at level max, with nothing beside it: it names no class, function or constant under
  `Phaenon\` (`TestOutputsDependOnPHPOnly`, `../design/roadmap.md` D24).

### Tests, fixtures, golden files

- **Checker corpus** `internal/checker/testdata/*.phn`: one file per feature; expected diagnostics as
  `// want P2103` on the offending line (several codes comma-separated, optional `"message
  substring"`), an extra check marked after its code: `// want P2301 extra`, `// want P2103 extra
  "substring"`. The set of (line, code, kind) triples must match exactly, and each file is checked
  a second time with the extra checks off, where the marked findings must be gone and every other
  one must stay, word for word. Vendor fixtures live under
  `testdata/vendor/` (PSR-4 root `Acme\`). The file's opening comment lines may say `// target: 8.6`
  (the floor, 8.5, otherwise) and `// deprecations: on`. A rule that takes several files, as a type
  alias found from another file does, has a directory under `testdata/programs/`: every `.phn` in
  it is checked as one program (`TestGoldenPrograms`), each with its own `// want` comments.
- **PHPStan parity**, held in both directions by `TestPHPStanParity`:
  - PHPStan judges each golden as the emitter compiles it, its lines read through the line map:
    a parity finding is one the output draws (D33), and the output is not the source read as PHP
    where the emitter rewrites plain PHP, as it does an overriding method's native types.
  - The checker is never more lenient than PHPStan: a line PHPStan flags is one the corpus expects
    a finding on. A PHPStan rule Phaenon deliberately lacks goes into the allow-list in
    `internal/checker/phpstan_test.go` with its reason; where PHPStan reports on another line a
    mistake the checker reports, the allowance names those lines (`allowAt`) and no file.
  - What the checker reports above PHPStan is accounted for: a finding the corpus expects on a
    line PHPStan does not flag is a language rule by its code, or an extra check marked on its
    line, or one of the findings `checkerAlone` names there, by file, code and line, with the
    reason it stands unmarked: an extra check by what it says, which the place that reports it
    cannot prove to be one (`../design/checker.md` §10), what PHP itself refuses, something of
    the source that the emitter rewrites, an artifact of PHPStan's line or version, a false
    finding waiting for its fix. The run fails for any other, and for an entry
    whose line has no such finding; a change that moves a listed line moves its entry. The table
    is to shrink, and a change does not add to it what it could mark or fix. "PHP refuses it" is
    held to php: the run loads the compiled golden, and php must refuse it for that line, or
    throw there when the code `thrownWhenRun` names is run.
  - A line whose findings are all marked `extra` is one PHPStan does not flag: a finding PHPStan
    reports too is a parity finding. A rule the allow-list has, because the checker lacks it,
    may still speak on such a line; the run names each of those lines with its identifier
    (`besideExtra`) and fails for one it does not name. The files with syntax only Phaenon has, which the run
    otherwise skips, are compiled and held to this one rule where they carry marks.
- **Emitter goldens** `internal/emit/testdata/X.phn` → `X.php`: regenerate with `PHAENON_UPDATE=1`,
  never edit by hand, and read the diff before committing it, the map line included. A directory
  under `testdata/programs/` is one program of several files, each `X.phn` compiled to the `X.php`
  beside it (`TestPrograms`), and PHPStan analyses its outputs together; a `run.php` in the
  directory is run under php and held to `run.out`, for what PHP checks only when code runs.
- **Line map vectors** `internal/linemap/testdata/vectors.json` are the reference of the format's
  three readers; the PhpStorm plugin and `phaenon/debug` keep copies, which
  `TestVectorCopiesFresh` compares.
- **Project file vectors** `cmd/phn/testdata/project-files.json` are the reference of how
  `phaenon.json` is read, by the compiler (`TestProjectFileVectors`) and by the plugin's PHP
  (`TestProjectFileReadersAgree` in `internal/distribution`, which needs `php` and no Composer): a
  change of either reader starts as a vector. Each vector is read two ways, as the project's own
  file (`readProject`, where a key the compiler does not know is an error) and as an installed
  package's (`readInstalledProject` and the plugin, where it is passed over: `../design/tooling.md`
  T19); the two differ in nothing else, and the plugin reads an installed package's file as the
  compiler does, over every vector. The two decode with different libraries (Go's, PHP's), so the
  compiler refuses by name what PHP's decoder refuses and Go's would read (bytes that are no
  UTF-8, half a surrogate pair, a key that begins with U+0000, nesting past 511 values, `null` in
  a list of strings, the text `null`); no file is known that one reads and the other refuses, and
  one that turned up would go into the vectors. The list of known keys is in the vectors too,
  and both readers are held to it. A new key is one an older compiler may pass over; a
  change that must never be passed over is a new shape of a known key's value, which every
  reader refuses. `committed-outputs.json` beside
  it is the same for the check of an installed package's committed roots, trees with the errors
  they give, whole (`TestCommittedOutputVectors`, `TestCommittedOutputChecksAgree`): the error's
  text is changed there, and then in `cmd/phn/vendor.go` and `composer/src/ProjectFile.php`.
  `earlier-builds.json` is the same for what both remove from a committed root that holds the
  stamp of an earlier build, trees with the lines printed and every path left
  (`TestEarlierBuildVectors`, `TestEarlierBuildsAgree`): `cmd/phn/earlier.go` and
  `composer/src/EarlierBuild.php` delete files in an installed package, so a change of either
  starts as a vector, and a new way to be unsure removes nothing. The plugin may refuse where
  `phn` removes, and never removes where `phn` refuses: that includes the plugin's walk of the
  sources (`ProjectFile::sources`), which decides whether a package is whole. Neither removes
  anything from a package whose project file has a key it does not know (`ProjectFile::$unknown`,
  `project.ignored`), though both read, check and build it.
- **Migrate goldens** `internal/migrate/testdata/lift/X.php` → `X.phn` + `X.notes` (the tags left
  in place and why): same `PHAENON_UPDATE=1` rule; the `.phn` must parse and lift to itself.
- **Format goldens** `internal/format/testdata/X.phn` → `X.golden.phn`: the same `PHAENON_UPDATE=1`
  rule; the golden formats to itself. `PHAENON_FMT_TREE=<dir> go test ./internal/format -run
  TestTree` formats a dogfood tree in memory.
- **Printer golden** `internal/printer/testdata/sample.golden`: regenerate with
  `phn print --php testdata/sample.php`.
- **Constraint vectors** `internal/semver/testdata/constraints.json`: Composer constraints, each
  with the versions of the file's list that satisfy it, `"refused"` where Composer refuses it and
  `"unread"` where Composer reads it and `internal/semver` does not. Composer is the oracle: a
  vector is added as its constraint alone and filled with `PHAENON_UPDATE=1 PHAENON_COMPOSER=…
  go test ./internal/semver -run TestComposerAgrees`. The reader is to read less than Composer
  and never differently, which is an aim the vectors measure and do not prove: a difference
  found becomes a vector, and a spelling the reader is not sure of becomes `"unread"`, not a
  guess. The test asks whatever Composer the machine has, so a new composer/semver can turn it
  red in a pull request that touched nothing here. Then run it with `PHAENON_UPDATE=1` and read
  the diff of the file: an answer that changed for a constraint the reader reads is a change of
  the reader to make, or the constraint becomes `"unread"`; nothing else in the diff asks for
  code.
- A `.phn` fixture is PHP without `<?php`. Docblocks: one tag per line (PHPStan ignores the rest).
- Golden files and `stdlib/php-src` are byte-sensitive: no formatters, no whitespace clean-up
  (`.editorconfig` exempts them).

### Git and commits

- One change per commit, staged by path: a reviewer reads a diff that is about one thing, and
  goldens, generated files and the design text that go with a change travel in the same commit.
- **Commit messages follow [Conventional Commits](https://www.conventionalcommits.org):** `type(scope):
  subject`, the scope a package or area (`feat(checker):`, `fix(emit):`, `docs(design):`), `!` for
  a breaking change to the language or the CLI, and a body that says what changed and why. **No
  attribution lines, no `Co-Authored-By`, no "Generated with"** — the repositories are open
  source. The same rule holds in `design`, `debug`, `jetbrains` and `vscode`.
- **A PR is squash-merged, so its title becomes the commit on `main` that release-please reads** to
  version the next release and write `CHANGELOG.md`: the title is a Conventional Commit header whose
  release impact (`!` or a `BREAKING CHANGE:` footer, then `feat`, then `fix` and `revert`, then the
  rest) equals the highest of the PR's commits, which `pr-semantics.yml` checks.
- **Every PR targets `main`; none is stacked on another PR's branch.** CI and the semantics gate
  start only on PRs into `main`, and when the branch under a stacked PR is deleted GitHub closes
  the PR, which cannot be given another base afterwards and has to be opened anew (2026-11-13:
  #21, stacked on #20). Work that depends on an unmerged PR goes into that PR, or waits for the
  merge and then branches from `main`. The same rule holds in `design`, `debug`, `jetbrains` and
  `vscode`.
- **`composer.json`'s branch alias of `dev-main`** (`extra.branch-alias`) is the version Composer
  takes the main branch for. The release PR's workflow writes it at each release's minor version
  (`tools/release`), and `release.yml` checks it there, so it is not edited by hand, with one
  exception: a change that adds a key to `phaenon.json` is a `feat`, comes in the next minor
  release, and moves the alias to that line (`0.5.x-dev` for a key of 0.5.0) together with the
  key's entry in `keyReleases`. A library's `conflict` below that release would otherwise keep
  out a project on the main branch, whose compiler reads the key; `TestBranchAliasCoversTheKeys`
  fails for a key whose release is above the alias.
- **A key of `phaenon.json` is added with its release** (`cmd/phn/conflict.go`): the next release
  in `keyReleases`, `earlierReleases` extended to the last release made, the alias moved as above.
  `TestKeyReleases` holds the three to the reader's keys and to `CHANGELOG.md`.
  - **A key is lower-case words joined by dashes** (`reflected-attributes`;
    `../design/roadmap.md` D34), as `composer.json`'s keys are and the command line's switches.
    A key that is respelt is a new key with its own release; the earlier spelling stays a field
    of the reader with a `spelt` tag naming the new one, is read as it with a warning (`P4016`)
    until the release its comment names, keeps its own release in `keyReleases`, and the two in
    one file are refused. The plugin's reader takes both spellings too, and the vectors hold
    each case.
  - **What the tests cannot see is when a key was merged.** A key given a release that was
    already made passes them, although that release does not read the key and a library's
    `conflict` then lets it in. Whoever reviews a change that adds a key checks that the release
    it is given is not in `CHANGELOG.md`, and again at the merge when a release came in between.
  - **When a release gets another number than the table assumed** (a `Release-As`, a key merged
    as something else than a `feat`), CI is red on the release PR, and the message says which
    case it is. The first release made after a key was merged is the one that reads it: give the
    key that release in `keyReleases`. `earlierReleases` stays the releases from before it, and
    the alias on `main` stands at that release's line or above. Then change what names the old
    number: the tests of the check (`cmd/phn/conflict_test.go`,
    `internal/distribution/alias_test.go`), the usage text in `cmd/phn/main.go`, the README's
    section on the compilers a library keeps out, and `../design/tooling.md` §3.7 and T20. The
    edit is made on `main`, which release-please rebuilds its branch from.
  - A release the changelog lists and `earlierReleases` lacks is one of two things, which the
    tree does not tell apart: cut before the key was merged, it goes into the list; cut after,
    the key's release in the table is what is wrong. `git tag --contains` of the commit that
    added the key says which, and the two repairs go opposite ways.
- `go.mod`'s module line is `github.com/phaenonlang/phaenon`. GoLand has rewritten it to `module
  phaenon` before, which breaks every import of the repository's own packages: put the line back by
  hand and never commit the rewritten one (`go mod init` or `go mod tidy` repairs it the wrong way).
